package oracle

import (
	"cmp"
	"context"
	"net/netip"
	"slices"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	anywhere          = "0.0.0.0/0"
	widest, narrowest = 16, 30
	mainRole          = "main"
	gatewayRole       = "gateway"
)

func cidr(field, text string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(text)
	if err != nil || !p.Addr().Is4() || p != p.Masked() {
		return p, protocol.Invalid(field, "%q is not a range of addresses like 10.0.0.0/16.", text)
	}
	if p.Bits() < widest || p.Bits() > narrowest {
		return p, protocol.Invalid(field, "Oracle Cloud takes ranges from /%d to /%d, and %s is not one.", widest, narrowest, text)
	}
	return p, nil
}

func subnetRole(text string) string { return "subnet-" + hash(text, 8) }

type wiring = steps.Op[contract.CreateNetworkParams, state]

func planned(ctx context.Context, a account, op *wiring) (region, error) {
	p := &op.Params
	if p.Name == "" {
		return region{}, protocol.Invalid("name", "The network needs a name.")
	}
	whole, err := cidr("range", p.Range)
	if err != nil {
		return region{}, err
	}
	r, _, _, err := a.resolve(ctx, "location", p.Location)
	if err != nil {
		return r, err
	}
	for _, one := range p.Subnets {
		part, err := cidr("subnets", one.Range)
		if err != nil {
			return r, err
		}
		if !whole.Contains(part.Addr()) || part.Bits() < whole.Bits() {
			return r, protocol.Invalid("subnets", "%s is not inside %s.", one.Range, p.Range)
		}
		if one.Location != "" && regionOf(one.Location) != r.name {
			return r, protocol.Invalid("subnets", "A network of Oracle Cloud is in one region, and %s is not in %s.", one.Location, r.name)
		}
	}
	return r, nil
}

// createNetwork makes a network that reaches the internet. The routes and the
// closed door go in the table and in the list every network is born with, which
// go away along with it.
var createNetwork = creating("network", map[string]action[contract.CreateNetworkParams]{
	"network": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		r, err := planned(ctx, a, op)
		if err != nil {
			return steps.Next{}, err
		}
		op.State.Region = r.name
		_, wait, err := create(ctx, op, making{kind: contract.TypeNetwork, role: mainRole, name: op.Params.Name, more: op.Params.Labels, list: things(r.networks, r.ofNetwork),
			ask: func(ctx context.Context, tags map[string]string) (thing, error) {
				out, err := r.network.CreateVcn(ctx, core.CreateVcnRequest{OpcRetryToken: token(op, mainRole), CreateVcnDetails: core.CreateVcnDetails{CompartmentId: &r.compartment,
					CidrBlocks: []string{op.Params.Range}, DisplayName: &op.Params.Name, FreeformTags: tags}})
				return r.ofNetwork(out.Vcn), err
			}})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("close"), nil
	},
	"close": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		n, r, err := a.madeNetwork(ctx, op)
		if err != nil {
			return early(op, steps.Next{}, err, op.Resource(contract.TypeNetwork, mainRole))
		}
		if n.LifecycleState != core.VcnLifecycleStateAvailable {
			return waiting("Waiting for the network"), nil
		}
		return steps.Go("gateway"), r.close(ctx, n)
	},
	"gateway": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		n, r, err := a.madeNetwork(ctx, op)
		if err != nil {
			return steps.Next{}, err
		}
		made, wait, err := create(ctx, op, making{kind: contract.TypeGateway, role: gatewayRole, more: op.Params.Labels, list: things(r.gateways, r.ofGateway),
			ask: func(ctx context.Context, tags map[string]string) (thing, error) {
				out, err := r.network.CreateInternetGateway(ctx, core.CreateInternetGatewayRequest{OpcRetryToken: token(op, gatewayRole), CreateInternetGatewayDetails: core.CreateInternetGatewayDetails{
					CompartmentId: &r.compartment, VcnId: n.Id, IsEnabled: new(true), DisplayName: &op.Params.Name, FreeformTags: tags}})
				return r.ofGateway(out.InternetGateway), err
			}})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return early(op, steps.Go("subnet"), r.route(ctx, n, &made.ID), made)
	},
	"subnet": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		wanted := op.Params.Subnets
		if len(wanted) == 0 {
			wanted = []contract.SubnetParams{{Range: op.Params.Range}}
		}
		if op.State.Index >= len(wanted) {
			return steps.Go("result"), nil
		}
		n, r, err := a.madeNetwork(ctx, op)
		if err != nil {
			return steps.Next{}, err
		}
		wait, err := makeSubnet(ctx, r, op, n, wanted[op.State.Index].Range, op.Params.Labels)
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		op.State.Index++
		return steps.Go("subnet"), nil
	},
	"result": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		n, r, err := a.madeNetwork(ctx, op)
		if err != nil {
			return steps.Next{}, err
		}
		if ready, err := r.usable(ctx, n, max(len(op.Params.Subnets), 1)); err != nil || !ready {
			return waiting("Waiting for the network"), err
		}
		out, err := r.fullNetwork(ctx, n)
		return steps.Finish(out), err
	},
})

// usable says whether as many subnets are ready for servers.
func (r region) usable(ctx context.Context, n core.Vcn, many int) (bool, error) {
	all, err := r.subnets(ctx)
	ready := 0
	for _, s := range all {
		if value(s.VcnId) == value(n.Id) && s.LifecycleState == core.SubnetLifecycleStateAvailable {
			ready++
		}
	}
	return ready >= many, err
}

func (a account) madeNetwork(ctx context.Context, op *wiring) (core.Vcn, region, error) {
	return a.network(ctx, op.Resource(contract.TypeNetwork, mainRole).Ref)
}

// close leaves to the firewalls what comes in: this list opens to everybody
// the way in of SSH, and what it opens no firewall can close. What stays tells
// a server that something it sent was too big.
func (r region) close(ctx context.Context, n core.Vcn) error {
	_, err := r.network.UpdateSecurityList(ctx, core.UpdateSecurityListRequest{SecurityListId: n.DefaultSecurityListId, UpdateSecurityListDetails: core.UpdateSecurityListDetails{
		IngressSecurityRules: []core.IngressSecurityRule{{Protocol: new(icmp), Source: new(anywhere), IcmpOptions: &core.IcmpOptions{Type: new(3), Code: new(4)}}},
		EgressSecurityRules:  []core.EgressSecurityRule{{Protocol: new("all"), Destination: new(anywhere)}}}})
	return said(err)
}

// route sends to the internet what is not for the network, or nothing at all.
func (r region) route(ctx context.Context, n core.Vcn, gateway *string) error {
	rules := []core.RouteRule{}
	if gateway != nil {
		rules = append(rules, core.RouteRule{NetworkEntityId: gateway, Destination: new(anywhere), DestinationType: core.RouteRuleDestinationTypeCidrBlock})
	}
	_, err := r.network.UpdateRouteTable(ctx, core.UpdateRouteTableRequest{RtId: n.DefaultRouteTableId, UpdateRouteTableDetails: core.UpdateRouteTableDetails{RouteRules: rules}})
	return said(err)
}

// makeSubnet makes one that covers all the zones of the region: Oracle does
// not bill what they send each other.
func makeSubnet[P any](ctx context.Context, r region, op *steps.Op[P, state], n core.Vcn, text string, more contract.Labels) (*steps.Next, error) {
	role := subnetRole(text)
	_, wait, err := create(ctx, op, making{kind: contract.TypeSubnet, role: role, more: more, list: things(r.subnets, r.ofSubnet),
		ask: func(ctx context.Context, tags map[string]string) (thing, error) {
			out, err := r.network.CreateSubnet(ctx, core.CreateSubnetRequest{OpcRetryToken: token(op, role), CreateSubnetDetails: core.CreateSubnetDetails{
				CompartmentId: &r.compartment, VcnId: n.Id, CidrBlock: &text, DisplayName: n.DisplayName, FreeformTags: tags}})
			return r.ofSubnet(out.Subnet), err
		}})
	return wait, err
}

func (r region) toNetwork(n core.Vcn, subnets []core.Subnet, plugs []core.VnicAttachment) contract.Network {
	t := r.ofNetwork(n)
	out := contract.Network{Ref: t.ref(), Name: t.name, Range: value(n.CidrBlock), Subnets: []contract.Subnet{}, Servers: []string{}, Labels: t.labels, CreatedAt: &t.made}
	if len(n.CidrBlocks) > 0 {
		out.Range = n.CidrBlocks[0]
	}
	mine := map[string]bool{}
	for _, s := range subnets {
		if value(s.VcnId) != t.id {
			continue
		}
		mine[value(s.Id)] = true
		out.Subnets = append(out.Subnets, contract.Subnet{ID: value(s.Id), Range: value(s.CidrBlock), Location: cmp.Or(short(value(s.AvailabilityDomain)), r.name), Gateway: value(s.VirtualRouterIp)})
	}
	slices.SortFunc(out.Subnets, func(x, y contract.Subnet) int {
		p, _ := netip.ParsePrefix(x.Range)
		q, _ := netip.ParsePrefix(y.Range)
		return p.Addr().Compare(q.Addr())
	})
	for _, p := range plugs {
		if mine[value(p.SubnetId)] && !slices.Contains(out.Servers, value(p.InstanceId)) {
			out.Servers = append(out.Servers, value(p.InstanceId))
		}
	}
	return out
}

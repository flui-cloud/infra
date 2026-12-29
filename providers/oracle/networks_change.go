package oracle

import (
	"context"
	"slices"
	"strconv"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

func (r region) allPlugs(ctx context.Context) ([]core.VnicAttachment, error) {
	return r.plugs(ctx, nil)
}

func (r region) fullNetwork(ctx context.Context, n core.Vcn) (contract.Network, error) {
	var subnets []core.Subnet
	var plugs []core.VnicAttachment
	err := module.Together(ctx, module.Into(&subnets, r.subnets), module.Into(&plugs, r.allPlugs))
	return r.toNetwork(n, subnets, plugs), err
}

func listNetworks(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.NetworksResult, error) {
	out := contract.NetworksResult{Networks: []contract.Network{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := everywhere(ctx, a, func(ctx context.Context, r region) ([]contract.Network, error) {
		var all []core.Vcn
		var subnets []core.Subnet
		var plugs []core.VnicAttachment
		err := module.Together(ctx, module.Into(&all, r.networks), module.Into(&subnets, r.subnets), module.Into(&plugs, r.allPlugs))
		here := []contract.Network{}
		for _, n := range all {
			if err == nil && r.ofNetwork(n).carries(p.Labels) {
				here = append(here, r.toNetwork(n, subnets, plugs))
			}
		}
		return here, err
	})
	out.Networks = append(out.Networks, found...)
	return out, err
}

func getNetwork(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Network, error) {
	a, err := open(c)
	if err != nil {
		return contract.Network{}, err
	}
	n, r, err := a.network(ctx, p.Ref)
	if err != nil {
		return contract.Network{}, err
	}
	return r.fullNetwork(ctx, n)
}

// deleteNetwork takes with it the subnets and the way to the internet, and
// only once no server and no firewall is left.
var deleteNetwork = one(func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
	n, r, err := a.network(ctx, op.Params.Ref)
	if protocol.Is(err, protocol.NotFound) {
		return steps.Finish(nil), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	full, err := r.fullNetwork(ctx, n)
	if err != nil {
		return steps.Next{}, err
	}
	if len(full.Servers) > 0 {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "A server is still connected to the network.").After(2 * pace)
	}
	if err := r.unguarded(ctx, n); err != nil {
		return steps.Next{}, err
	}
	for _, s := range full.Subnets {
		if err := r.dropSubnet(ctx, s.ID); err != nil {
			return steps.Next{}, err
		}
	}
	doing := waiting("Deleting the network")
	if len(full.Subnets) > 0 {
		return doing, nil
	}
	gateways, err := r.gateways(ctx)
	if err != nil {
		return steps.Next{}, err
	}
	gateways = slices.DeleteFunc(gateways, func(g core.InternetGateway) bool { return value(g.VcnId) != value(n.Id) })
	for _, g := range gateways {
		if err := r.dropGateway(ctx, g); err != nil {
			return steps.Next{}, err
		}
	}
	if len(gateways) > 0 {
		return doing, nil
	}
	return doing, r.dropNetwork(ctx, value(n.Id))
})

// unguarded says what holds a network back: Oracle would only answer that it
// is in use.
func (r region) unguarded(ctx context.Context, n core.Vcn) error {
	walls, err := r.walls(ctx)
	for _, g := range walls {
		if value(g.VcnId) == value(n.Id) {
			return protocol.Errorf(protocol.Conflict, "The firewall %s is still in the network.", value(g.DisplayName)).After(2 * pace)
		}
	}
	return err
}

func (r region) dropSubnet(ctx context.Context, id string) error {
	_, err := r.network.DeleteSubnet(ctx, core.DeleteSubnetRequest{SubnetId: &id})
	return going(err)
}

// dropGateway first takes away the routes that lead to it.
func (r region) dropGateway(ctx context.Context, g core.InternetGateway) error {
	networks, err := r.networks(ctx)
	if err != nil {
		return err
	}
	for _, n := range networks {
		if value(n.Id) != value(g.VcnId) {
			continue
		}
		if err := going(r.route(ctx, n, nil)); err != nil {
			return err
		}
	}
	_, err = r.network.DeleteInternetGateway(ctx, core.DeleteInternetGatewayRequest{IgId: g.Id})
	return going(err)
}

func (r region) dropNetwork(ctx context.Context, id string) error {
	_, err := r.network.DeleteVcn(ctx, core.DeleteVcnRequest{VcnId: &id})
	return going(err)
}

var addSubnet = creating("do", map[string]action[contract.ChangeSubnetParams]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.ChangeSubnetParams, state]) (steps.Next, error) {
		p := op.Params.Subnet
		if _, err := cidr("range", p.Range); err != nil {
			return steps.Next{}, err
		}
		n, r, err := a.network(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if p.Location != "" && regionOf(p.Location) != r.name {
			return steps.Next{}, protocol.Invalid("location", "This network is in %s, and %s is not.", r.name, p.Location)
		}
		all, err := r.subnets(ctx)
		if err != nil {
			return steps.Next{}, err
		}
		at := slices.IndexFunc(all, func(s core.Subnet) bool { return value(s.VcnId) == value(n.Id) && value(s.CidrBlock) == p.Range })
		if at < 0 {
			wait, err := makeSubnet(ctx, r, op, n, p.Range, nil)
			if wait != nil || err != nil {
				return steps.OrWait(wait), err
			}
		}
		if at < 0 || all[at].LifecycleState != core.SubnetLifecycleStateAvailable {
			return waiting("Waiting for the subnet"), nil
		}
		out, err := r.fullNetwork(ctx, n)
		return steps.Finish(out), err
	},
})

var deleteSubnet = one(func(ctx context.Context, a account, op *steps.Op[contract.ChangeSubnetParams, state]) (steps.Next, error) {
	n, r, err := a.network(ctx, op.Params.Ref)
	if err != nil {
		return steps.Next{}, err
	}
	full, err := r.fullNetwork(ctx, n)
	if err != nil {
		return steps.Next{}, err
	}
	at := slices.IndexFunc(full.Subnets, func(s contract.Subnet) bool { return s.Range == op.Params.Subnet.Range })
	if at < 0 {
		return steps.Finish(full), nil
	}
	plugs, err := r.allPlugs(ctx)
	if err != nil {
		return steps.Next{}, err
	}
	used := slices.DeleteFunc(plugs, func(p core.VnicAttachment) bool { return value(p.SubnetId) != full.Subnets[at].ID })
	if len(used) > 0 {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "%s still has %s in this subnet.", full.Name, count(len(used)))
	}
	return waiting("Deleting the subnet"), r.dropSubnet(ctx, full.Subnets[at].ID)
})

func count(servers int) string {
	if servers == 1 {
		return "a server"
	}
	return strconv.Itoa(servers) + " servers"
}

package azure

import (
	"context"
	"net/netip"
	"slices"
	"strconv"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v13"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	mainRole          = "main"
	widest, narrowest = 8, 29
)

func cidr(field, text string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(text)
	if err != nil || !p.Addr().Is4() || p != p.Masked() {
		return p, protocol.Invalid(field, "%q is not a range of addresses like 10.0.0.0/16.", text)
	}
	if p.Bits() < widest || p.Bits() > narrowest {
		return p, protocol.Invalid(field, "This module takes ranges from /%d to /%d, and %s is not one.", widest, narrowest, text)
	}
	return p, nil
}

func subnetName(text string) string { return "subnet-" + hash(text, 8) }

// subnet has no way out of its own: a server without a public address stays
// inside, and Azure does not lend it one nobody chose.
func subnet(text string) *armnetwork.Subnet {
	return &armnetwork.Subnet{Name: new(subnetName(text)), Properties: &armnetwork.SubnetPropertiesFormat{AddressPrefix: &text, DefaultOutboundAccess: new(false)}}
}

type wiring = steps.Op[contract.CreateNetworkParams, state]

// createNetwork makes the network with its subnets in one go.
var createNetwork = creating("ready", map[string]action[contract.CreateNetworkParams]{
	"ready": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		if err := planned(op.Params); err != nil {
			return steps.Next{}, err
		}
		return prepared("network", func(op *wiring) string { return op.Params.Location })(ctx, a, op)
	},
	"network": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		p := &op.Params
		name, where := named(p.Name), regionOf(p.Location)
		_, wait, err := create(ctx, op, making{kind: contract.TypeNetwork, role: mainRole, title: p.Name, name: name, place: where, more: p.Labels, doing: "Making the network",
			get: seen(a.network, ofNetwork, name),
			ask: func(ctx context.Context, tags map[string]*string) error {
				parts := []*armnetwork.Subnet{}
				for _, one := range wanted(*p) {
					parts = append(parts, subnet(one.Range))
				}
				_, err := a.networks.BeginCreateOrUpdate(ctx, a.group, name, armnetwork.VirtualNetwork{Location: &where, Tags: tags, Properties: &armnetwork.VirtualNetworkPropertiesFormat{
					AddressSpace: &armnetwork.AddressSpace{AddressPrefixes: []*string{&p.Range}}, Subnets: parts}}, nil)
				return err
			}})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		out, err := a.fullNetwork(ctx, name)
		return steps.Finish(out), err
	},
})

func wanted(p contract.CreateNetworkParams) []contract.SubnetParams {
	if len(p.Subnets) == 0 {
		return []contract.SubnetParams{{Range: p.Range}}
	}
	return p.Subnets
}

func planned(p contract.CreateNetworkParams) error {
	if p.Name == "" {
		return protocol.Invalid("name", "The network needs a name.")
	}
	whole, err := cidr("range", p.Range)
	if err != nil {
		return err
	}
	taken := []netip.Prefix{}
	for _, one := range p.Subnets {
		part, err := cidr("subnets", one.Range)
		if err != nil {
			return err
		}
		if !whole.Contains(part.Addr()) || part.Bits() < whole.Bits() {
			return protocol.Invalid("subnets", "%s is not inside %s.", one.Range, p.Range)
		}
		if slices.ContainsFunc(taken, part.Overlaps) {
			return protocol.Invalid("subnets", "%s has addresses of another subnet.", one.Range)
		}
		taken = append(taken, part)
		if one.Location != "" && regionOf(one.Location) != regionOf(p.Location) {
			return protocol.Invalid("subnets", "A network in Azure is in one region, and %s is not in %s.", one.Location, regionOf(p.Location))
		}
	}
	return nil
}

// ranged is the range of a subnet, which Azure writes in one of two places.
func ranged(s *armnetwork.Subnet) string {
	p := orNew(s.Properties)
	if len(p.AddressPrefixes) > 0 {
		return value(p.AddressPrefixes[0])
	}
	return value(p.AddressPrefix)
}

func toNetwork(n *armnetwork.VirtualNetwork, cards []*armnetwork.Interface, servers []*armcompute.VirtualMachine) contract.Network {
	t, p := ofNetwork(n), orNew(n.Properties)
	out := contract.Network{Ref: t.ref(), Name: t.title, Subnets: []contract.Subnet{}, Servers: []string{}, Labels: t.labels}
	if space := orNew(p.AddressSpace).AddressPrefixes; len(space) > 0 {
		out.Range = value(space[0])
	}
	for _, s := range p.Subnets {
		one := contract.Subnet{ID: value(s.Name), Range: ranged(s), Location: t.region}
		if at, err := netip.ParsePrefix(one.Range); err == nil {
			one.Gateway = at.Masked().Addr().Next().String()
		}
		out.Subnets = append(out.Subnets, one)
	}
	slices.SortFunc(out.Subnets, func(x, y contract.Subnet) int {
		p, _ := netip.ParsePrefix(x.Range)
		q, _ := netip.ParsePrefix(y.Range)
		return p.Addr().Compare(q.Addr())
	})
	for _, c := range cards {
		if network, _ := within(c); network != "" && network == leaf(n.Name) {
			if id := holderOf(c, servers); id != "" && !slices.Contains(out.Servers, id) {
				out.Servers = append(out.Servers, id)
			}
		}
	}
	return out
}

func (a account) fullNetwork(ctx context.Context, name string) (contract.Network, error) {
	var cards []*armnetwork.Interface
	var servers []*armcompute.VirtualMachine
	var n *armnetwork.VirtualNetwork
	err := module.Together(ctx, module.Into(&cards, a.allCards), module.Into(&servers, a.allServers), func(ctx context.Context) (err error) {
		n, err = a.network(ctx, name)
		return err
	})
	if err != nil {
		return contract.Network{}, err
	}
	return toNetwork(n, cards, servers), nil
}

func listNetworks(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.NetworksResult, error) {
	out := contract.NetworksResult{Networks: []contract.Network{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	var all []*armnetwork.VirtualNetwork
	var cards []*armnetwork.Interface
	var servers []*armcompute.VirtualMachine
	err = module.Together(ctx, module.Into(&all, a.allNetworks), module.Into(&cards, a.allCards), module.Into(&servers, a.allServers))
	for _, n := range all {
		if err == nil && ofNetwork(n).carries(p.Labels) {
			out.Networks = append(out.Networks, toNetwork(n, cards, servers))
		}
	}
	return out, err
}

func getNetwork(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Network, error) {
	a, err := open(c)
	if err != nil {
		return contract.Network{}, err
	}
	n, err := byRef(ctx, p.Ref, "network", a.network, ofNetwork)
	if err != nil {
		return contract.Network{}, err
	}
	return a.fullNetwork(ctx, value(n.Name))
}

// deleteNetwork takes the subnets with it, and only once no server is left.
var deleteNetwork = one(func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
	n, err := byRef(ctx, op.Params.Ref, "network", a.network, ofNetwork)
	if protocol.Is(err, protocol.NotFound) {
		return steps.Finish(nil), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	cards, err := a.allCards(ctx)
	if err != nil {
		return steps.Next{}, err
	}
	if slices.ContainsFunc(cards, func(c *armnetwork.Interface) bool { network, _ := within(c); return network == leaf(n.Name) }) {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "A server is still connected to the network.").After(2 * pace)
	}
	return waiting("Deleting the network"), a.dropNetwork(ctx, ofNetwork(n))
})

func (a account) dropNetwork(ctx context.Context, t thing) error {
	if t.state == deleting {
		return nil
	}
	_, err := a.networks.BeginDelete(ctx, a.group, t.name, nil)
	return going(err)
}

// addSubnet writes the one that is new, and not the network: that would write
// all the others again.
var addSubnet = one(func(ctx context.Context, a account, op *steps.Op[contract.ChangeSubnetParams, state]) (steps.Next, error) {
	p := op.Params.Subnet
	part, err := cidr("range", p.Range)
	if err != nil {
		return steps.Next{}, err
	}
	n, err := byRef(ctx, op.Params.Ref, "network", a.network, ofNetwork)
	if err != nil {
		return steps.Next{}, err
	}
	out, err := a.fullNetwork(ctx, value(n.Name))
	if err != nil {
		return steps.Next{}, err
	}
	if p.Location != "" && regionOf(p.Location) != out.Location {
		return steps.Next{}, protocol.Invalid("location", "This network is in %s, and %s is not.", out.Location, p.Location)
	}
	for _, s := range orNew(n.Properties).Subnets {
		if ranged(s) != p.Range {
			continue
		}
		if value(orNew(s.Properties).ProvisioningState) == armnetwork.ProvisioningStateSucceeded {
			return steps.Finish(out), nil
		}
		return waiting("Making the subnet"), nil
	}
	if whole, err := netip.ParsePrefix(out.Range); err == nil && (!whole.Contains(part.Addr()) || part.Bits() < whole.Bits()) {
		return steps.Next{}, protocol.Invalid("range", "%s is not inside %s.", p.Range, out.Range)
	}
	_, err = a.subnets.BeginCreateOrUpdate(ctx, a.group, value(n.Name), subnetName(p.Range), *subnet(p.Range), nil)
	return waiting("Making the subnet"), said(err)
})

var deleteSubnet = one(func(ctx context.Context, a account, op *steps.Op[contract.ChangeSubnetParams, state]) (steps.Next, error) {
	n, err := byRef(ctx, op.Params.Ref, "network", a.network, ofNetwork)
	if err != nil {
		return steps.Next{}, err
	}
	all := orNew(n.Properties).Subnets
	at := slices.IndexFunc(all, func(s *armnetwork.Subnet) bool { return ranged(s) == op.Params.Subnet.Range })
	if at < 0 {
		out, err := a.fullNetwork(ctx, value(n.Name))
		return steps.Finish(out), err
	}
	cards, err := a.allCards(ctx)
	if err != nil {
		return steps.Next{}, err
	}
	in := 0
	for _, c := range cards {
		if network, part := within(c); network == leaf(n.Name) && part == leaf(all[at].Name) {
			in++
		}
	}
	if in > 0 {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "%s still has %s in this subnet.", ofNetwork(n).title, count(in))
	}
	_, err = a.subnets.BeginDelete(ctx, a.group, value(n.Name), value(all[at].Name), nil)
	return waiting("Deleting the subnet"), going(err)
})

func count(servers int) string {
	if servers == 1 {
		return "a server"
	}
	return strconv.Itoa(servers) + " servers"
}

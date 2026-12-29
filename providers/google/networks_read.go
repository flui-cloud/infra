package google

import (
	"cmp"
	"context"
	"net/netip"
	"slices"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// parts are the subnets of a network.
func parts(n *compute.Network, all []*compute.Subnetwork) []*compute.Subnetwork {
	return slices.DeleteFunc(slices.Clone(all), func(s *compute.Subnetwork) bool { return path(s.Network) != path(n.SelfLink) })
}

// inside are the servers of a network.
func inside(n *compute.Network, all []*compute.Instance) []*compute.Instance {
	return slices.DeleteFunc(slices.Clone(all), func(s *compute.Instance) bool {
		return !slices.ContainsFunc(s.NetworkInterfaces, func(i *compute.NetworkInterface) bool { return path(i.Network) == path(n.SelfLink) })
	})
}

func toNetwork(n *compute.Network, subnets []*compute.Subnetwork, servers []*compute.Instance) contract.Network {
	t := ofNetwork(n)
	out := contract.Network{Ref: t.ref(), Name: t.title, Range: t.labels[rangeMark], Subnets: []contract.Subnet{}, Servers: []string{}, Labels: t.shown()}
	if !t.made.IsZero() {
		out.CreatedAt = &t.made
	}
	for _, s := range parts(n, subnets) {
		sub := ofSubnet(s)
		out.Subnets = append(out.Subnets, contract.Subnet{ID: sub.id, Range: s.IpCidrRange, Location: cmp.Or(sub.labels[placeMark], sub.region), Gateway: s.GatewayAddress})
	}
	slices.SortFunc(out.Subnets, func(x, y contract.Subnet) int {
		p, _ := netip.ParsePrefix(x.Range)
		q, _ := netip.ParsePrefix(y.Range)
		return p.Addr().Compare(q.Addr())
	})
	if out.Range == "" && len(out.Subnets) == 1 {
		out.Range = out.Subnets[0].Range
	}
	if out.Location == "" && len(out.Subnets) > 0 {
		out.Location = regionOf(out.Subnets[0].Location)
	}
	for _, s := range inside(n, servers) {
		out.Servers = append(out.Servers, digits(s.Id))
	}
	return out
}

func fullNetwork(ctx context.Context, a account, ref contract.Ref) (contract.Network, error) {
	n, err := byID(ctx, ref, "network", a.networks, ofNetwork)
	if err != nil {
		return contract.Network{}, err
	}
	var subnets []*compute.Subnetwork
	var servers []*compute.Instance
	err = module.Together(ctx, module.Into(&subnets, a.subnets), module.Into(&servers, a.servers))
	return toNetwork(n, subnets, servers), err
}

func listNetworks(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.NetworksResult, error) {
	out := contract.NetworksResult{Networks: []contract.Network{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	var all []*compute.Network
	var subnets []*compute.Subnetwork
	var servers []*compute.Instance
	err = module.Together(ctx, module.Into(&all, a.networks), module.Into(&subnets, a.subnets), module.Into(&servers, a.servers))
	for _, n := range all {
		if err == nil && ofNetwork(n).carries(p.Labels) {
			out.Networks = append(out.Networks, toNetwork(n, subnets, servers))
		}
	}
	return out, err
}

func getNetwork(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Network, error) {
	a, err := open(c)
	if err != nil {
		return contract.Network{}, err
	}
	return fullNetwork(ctx, a, p.Ref)
}

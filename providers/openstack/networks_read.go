package openstack

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
)

// says is whether the cloud gave this reason.
func says(err error, reason *regexp.Regexp) bool {
	var e *protocol.Error
	return errors.As(err, &e) && e.Provider != nil && reason.MatchString(e.Provider.Message)
}

// orNone reads a part of the network service this cloud may not have.
func orNone[T any](list func(ctx context.Context, region string) ([]T, error)) func(ctx context.Context, region string) ([]T, error) {
	return func(ctx context.Context, region string) ([]T, error) {
		all, err := list(ctx, region)
		if protocol.Is(err, protocol.NotFound) {
			return nil, nil
		}
		return all, err
	}
}

// bundle is a network and everything Flui made around it. The network itself
// can be gone already.
type bundle struct {
	region  string
	id      string
	network *cloud.NetworkInfo
	subnets []cloud.SubnetInfo
	ports   []cloud.GuardedPort
	routers []cloud.Router
	groups  []cloud.Group
}

func (b bundle) empty() bool {
	return b.network == nil && len(b.subnets)+len(b.routers)+len(b.groups) == 0
}

func (a *account) gather(ctx context.Context, region, id string) (bundle, error) {
	b := bundle{region: region, id: id}
	all := func(ctx context.Context) ([]cloud.GuardedPort, error) { return a.PortsOf(ctx, region, "") }
	err := module.Together(ctx,
		func(ctx context.Context) error {
			n, err := a.NetworkByID(ctx, region, id)
			if err == nil {
				b.network = &n
			}
			return module.Gone(err)
		},
		module.Into(&b.subnets, func(ctx context.Context) ([]cloud.SubnetInfo, error) { return a.Subnets(ctx, region) }),
		module.Into(&b.ports, all),
		module.Into(&b.routers, func(ctx context.Context) ([]cloud.Router, error) { return orNone(a.Routers)(ctx, region) }),
		module.Into(&b.groups, func(ctx context.Context) ([]cloud.Group, error) { return orNone(a.Groups)(ctx, region) }))
	b.subnets = slices.DeleteFunc(b.subnets, func(n cloud.SubnetInfo) bool { return n.NetworkID != id })
	b.routers = slices.DeleteFunc(b.routers, func(r cloud.Router) bool { l, _ := ofRouter(r, region); return l[labelNetwork] != id })
	b.groups = slices.DeleteFunc(b.groups, func(g cloud.Group) bool { l, _ := ofGroup(g, region); return l[labelNetwork] != id })
	return b, err
}

// whereIs finds the region of a network, also when only its parts are left.
func (a *account) whereIs(ctx context.Context, ref contract.Ref) (bundle, error) {
	region, id := module.Split(ref)
	found, err := module.Everywhere(ctx, module.Search(a.Regions(cloud.Network), region), func(ctx context.Context, region string) (bundle, error) {
		return a.gather(ctx, region, id)
	})
	for _, b := range found {
		if !b.empty() {
			return b, err
		}
	}
	return bundle{id: id}, err
}

func (a *account) theNetwork(ctx context.Context, ref contract.Ref) (bundle, error) {
	b, err := a.whereIs(ctx, ref)
	if err == nil && b.network == nil {
		err = missing("network")
	}
	return b, err
}

func (b bundle) toNetwork() contract.Network {
	return toNetwork(*b.network, b.region, b.subnets, b.ports)
}

func toNetwork(n cloud.NetworkInfo, region string, subnets []cloud.SubnetInfo, ports []cloud.GuardedPort) contract.Network {
	name, l := said(n.Name, n.Description, n.Tags)
	out := contract.Network{Ref: contract.Ref{ID: n.ID, Location: region}, Name: name, Subnets: []contract.Subnet{}, Servers: serversIn(n.ID, ports), Labels: l}
	for _, one := range subnets {
		if one.NetworkID == n.ID {
			out.Subnets = append(out.Subnets, contract.Subnet{ID: one.ID, Range: one.CIDR, Location: region, Gateway: one.GatewayIP})
		}
	}
	if len(out.Subnets) > 0 {
		out.Range = out.Subnets[0].Range
	}
	return out
}

// serversIn leaves out the ports of the network's own services, which have no
// server behind them.
func serversIn(network string, ports []cloud.GuardedPort) []string {
	out := []string{}
	for _, p := range ports {
		if p.NetworkID == network && p.DeviceID != "" && strings.HasPrefix(p.DeviceOwner, "compute:") && !slices.Contains(out, p.DeviceID) {
			out = append(out, p.DeviceID)
		}
	}
	return out
}

// own says whether a network is of this project. Somebody who runs the cloud
// sees those of every project.
func (a *account) own(n cloud.NetworkInfo) bool {
	return !n.External && !n.Shared && cmp.Or(n.ProjectID, n.TenantID, a.ProjectID()) == a.ProjectID()
}

func listNetworks(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.NetworksResult, error) {
	out := contract.NetworksResult{Networks: []contract.Network{}}
	a, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	found, err := module.Everywhere(ctx, a.Regions(cloud.Network), func(ctx context.Context, region string) ([]contract.Network, error) {
		all, err := a.Networks(ctx, region)
		if err != nil {
			return nil, err
		}
		all = slices.DeleteFunc(all, func(n cloud.NetworkInfo) bool {
			l, _ := ofNetwork(n, region)
			return !a.own(n) || !module.Has(l, p.Labels)
		})
		if len(all) == 0 {
			return nil, nil
		}
		subnets, err := a.Subnets(ctx, region)
		if err != nil {
			return nil, err
		}
		ports, err := a.PortsOf(ctx, region, "")
		list := make([]contract.Network, 0, len(all))
		for _, n := range all {
			list = append(list, toNetwork(n, region, subnets, ports))
		}
		return list, err
	})
	if err != nil {
		return out, err
	}
	out.Networks = append(out.Networks, slices.Concat(found...)...)
	return out, nil
}

func getNetwork(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Network, error) {
	a, err := open(ctx, c)
	if err != nil {
		return contract.Network{}, err
	}
	b, err := a.theNetwork(ctx, p.Ref)
	if err != nil {
		return contract.Network{}, err
	}
	return b.toNetwork(), nil
}

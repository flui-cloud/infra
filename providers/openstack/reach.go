package openstack

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
)

// The two ways a server gets a public address: one the cloud points at it, or
// a card of its own on the public network.
const (
	floating = "floating"
	direct   = "direct"
)

// The parts of the network service Flui looks for, by the name OpenStack gives
// them.
const (
	hasRouters      = "router"
	hasGroups       = "security-group"
	hasDescriptions = "standard-attr-description"
	hasTags         = "standard-attr-tag"
)

// site is what one region can do, as the cloud tells it.
type site struct {
	region   string
	has      map[string]bool
	networks []cloud.NetworkInfo
	subnets  []cloud.SubnetInfo
	quotas   map[string]cloud.Quota
	// given are the public addresses the project has already.
	given []cloud.Address
}

func (a *account) survey(ctx context.Context, region string) (site, error) {
	s := site{region: region}
	err := module.Together(ctx,
		func(ctx context.Context) (err error) { s.has, err = a.Extensions(ctx, region); return err },
		func(ctx context.Context) (err error) { s.networks, err = a.Networks(ctx, region); return err },
		func(ctx context.Context) (err error) { s.subnets, err = a.Subnets(ctx, region); return err },
		func(ctx context.Context) (err error) { s.given, err = orNone(a.Addresses)(ctx, region); return err },
		func(ctx context.Context) (err error) { s.quotas, err = a.NetworkQuotas(ctx, region); return err })
	return s, err
}

// full says whether nothing more of a kind can be made. What the cloud does not
// tell is not full.
func (s site) full(kind string) bool {
	left, known := s.quotas[kind].Left()
	_, told := s.quotas[kind]
	return told && known && left == 0
}

// ranges are the IPv4 ones of a network. Those of a public network are often
// hidden from who only uses the cloud.
func (s site) ranges(network string) []netip.Prefix {
	out := []netip.Prefix{}
	for _, one := range s.subnets {
		if p, err := netip.ParsePrefix(one.CIDR); err == nil && one.NetworkID == network && p.Addr().Is4() {
			out = append(out, p)
		}
	}
	return out
}

const mostNames = 3

// everybodys are the ones a server starts with, until its setup puts the choice
// of its cluster.
var everybodys = []string{"9.9.9.10", "1.1.1.1"}

// nameServers are the ones the cloud gives on its public networks, if it shows
// any.
func (s site) nameServers() []string {
	out := []string{}
	for _, one := range s.subnets {
		if !slices.ContainsFunc(s.networks, func(n cloud.NetworkInfo) bool { return n.External && n.ID == one.NetworkID }) {
			continue
		}
		for _, name := range one.DNSNameservers {
			if ip, err := netip.ParseAddr(name); err == nil && ip.Is4() && !slices.Contains(out, name) && len(out) < mostNames {
				out = append(out, name)
			}
		}
	}
	if len(out) == 0 {
		return everybodys
	}
	return out
}

var shared100 = netip.MustParsePrefix("100.64.0.0/10")

// inside says whether an address cannot be reached from the internet.
func inside(ip netip.Addr) bool { return ip.IsPrivate() || shared100.Contains(ip) }

// closed says whether the addresses of a network are known to be private ones.
func (s site) closed(network string) bool {
	return slices.ContainsFunc(s.subnets, func(one cloud.SubnetInfo) bool {
		p, err := netip.ParsePrefix(one.CIDR)
		return err == nil && one.NetworkID == network && forServers(one) && inside(p.Addr())
	})
}

// forServers leaves out the ranges a cloud keeps for its own routers. They are
// private even where the addresses of the servers are not.
func forServers(one cloud.SubnetInfo) bool {
	return len(one.ServiceTypes) == 0 || slices.ContainsFunc(one.ServiceTypes, func(kind string) bool { return strings.HasPrefix(kind, "compute:") })
}

// public is the network servers are reached through.
func (a *account) public(s site) (cloud.NetworkInfo, error) {
	outer, shared := []cloud.NetworkInfo{}, []cloud.NetworkInfo{}
	for _, n := range s.networks {
		if n.External {
			outer = append(outer, n)
		} else if n.Shared {
			shared = append(shared, n)
		}
	}
	if a.publicNetwork != "" {
		return a.chosen(s, outer, shared)
	}
	switch {
	case len(outer) == 1:
		return outer[0], nil
	case len(outer) > 1:
		return cloud.NetworkInfo{}, protocol.Invalid("publicNetwork", "There is more than one public network. Write in External network the one to use: %s.", names(outer))
	case len(shared) > 0:
		return cloud.NetworkInfo{}, protocol.Invalid("publicNetwork", "%s has no public network. If one of these gives servers a public address, write it in External network: %s.", s.region, names(shared))
	}
	return cloud.NetworkInfo{}, protocol.Errorf(protocol.NotSupported, "%s has no public network this project can see, so servers there could not be reached. Ask whoever runs the cloud.", s.region)
}

// chosen is the one the person wrote, by name or by id. Names are not unique.
func (a *account) chosen(s site, outer, shared []cloud.NetworkInfo) (cloud.NetworkInfo, error) {
	for _, some := range [][]cloud.NetworkInfo{outer, shared} {
		same := []cloud.NetworkInfo{}
		for _, n := range some {
			if n.ID == a.publicNetwork {
				return n, nil
			}
			if n.Name == a.publicNetwork {
				same = append(same, n)
			}
		}
		if len(same) == 1 {
			return same[0], nil
		}
		if len(same) > 1 {
			return cloud.NetworkInfo{}, protocol.Invalid("publicNetwork", "More than one public network is called %s. Write the id of one of these: %s.", a.publicNetwork, names(same))
		}
	}
	all := outer
	if len(all) == 0 {
		all = shared
	}
	if len(all) == 0 {
		return cloud.NetworkInfo{}, protocol.Invalid("publicNetwork", "%s has no public network called %s.", s.region, a.publicNetwork)
	}
	return cloud.NetworkInfo{}, protocol.Invalid("publicNetwork", "%s has no public network called %s. Write one of these: %s.", s.region, a.publicNetwork, names(all))
}

// names lists networks, with the id beside a name that is not enough.
func names(all []cloud.NetworkInfo) string {
	out := []string{}
	for _, n := range all {
		name := cmp.Or(n.Name, n.ID)
		if slices.ContainsFunc(all, func(o cloud.NetworkInfo) bool { return o.Name == n.Name && o.ID != n.ID }) {
			name = fmt.Sprintf("%s (%s)", n.Name, n.ID)
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// way is how servers of a region are reached.
type way struct {
	network cloud.NetworkInfo
	mode    string
}

// reach chooses the way for a new network. A network that is there already
// keeps its own.
func (a *account) reach(s site) (way, error) {
	n, err := a.public(s)
	if err != nil {
		return way{}, err
	}
	noFloating, noDirect := s.refusesFloating(n), s.refusesDirect(n)
	switch {
	case a.addresses == floating && noFloating != "":
		return way{}, protocol.Invalid("publicAddresses", "Floating addresses cannot be used in %s: %s.", s.region, noFloating)
	case a.addresses == direct && noDirect != "":
		return way{}, protocol.Invalid("publicAddresses", "Direct addresses cannot be used in %s: %s.", s.region, noDirect)
	case a.addresses != direct && noFloating == "":
		return way{n, floating}, nil
	case noDirect == "":
		return way{n, direct}, nil
	}
	return way{}, protocol.Errorf(protocol.NotSupported, "Servers in %s cannot get a public address. Floating addresses cannot be used: %s. Direct addresses cannot either: %s.", s.region, noFloating, noDirect)
}

func (s site) refusesFloating(n cloud.NetworkInfo) string {
	switch {
	case !n.External:
		return n.Name + " is a shared network, not a public one of the cloud"
	case !s.has[hasRouters]:
		return "this cloud has no routers"
	case !s.has[hasDescriptions] && !s.has[hasTags]:
		return "this cloud keeps no text on an address, so Flui could not find its own again"
	case s.quotas["router"].Limit == 0 && s.full("router"):
		return "the project may have no routers"
	case s.quotas["floatingip"].Limit == 0 && s.full("floatingip"):
		return "the project may have no floating IPs"
	}
	return ""
}

func (s site) refusesDirect(n cloud.NetworkInfo) string {
	switch {
	case !n.Shared:
		return "this cloud does not let servers join " + n.Name
	case s.closed(n.ID):
		// A node takes its first private address for the one of the cluster.
		return "the addresses of " + n.Name + " are private ones, which a server would take for those of its own network"
	}
	return ""
}

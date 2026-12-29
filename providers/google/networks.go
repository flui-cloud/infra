package google

import (
	"cmp"
	"context"
	"net/netip"
	"slices"
	"strconv"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const widest, narrowest = 8, 29

func cidr(field, text string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(text)
	if err != nil || !p.Addr().Is4() || p != p.Masked() {
		return p, protocol.Invalid(field, "%q is not a range of addresses like 10.0.0.0/16.", text)
	}
	if p.Bits() < widest || p.Bits() > narrowest {
		return p, protocol.Invalid(field, "Google Cloud takes ranges from /%d to /%d, and %s is not one.", widest, narrowest, text)
	}
	return p, nil
}

func subnetRole(text string) string { return "subnet-" + hash(text, 8) }

type wiring = steps.Op[contract.CreateNetworkParams, state]

// createNetwork makes a network that reaches the internet: Google gives every
// new one the way out.
var createNetwork = flow("network", map[string]action[contract.CreateNetworkParams]{
	"network": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		where, err := planned(ctx, a, op)
		if err != nil {
			return steps.Next{}, err
		}
		p := &op.Params
		text, err := described(p.Name, op.Labels(mainRole, p.Labels), rangeMark, p.Range, placeMark, where)
		if err != nil {
			return steps.Next{}, err
		}
		name := named(p.Name, maxName)
		wait, err := create(ctx, op, making{kind: contract.TypeNetwork, role: mainRole, title: p.Name, name: name, place: where, doing: "Making the network",
			get: func(ctx context.Context) (thing, error) {
				n, err := a.Networks.Get(a.project, name).Context(ctx).Do()
				if err != nil {
					return thing{}, said(err)
				}
				return ofNetwork(n), nil
			},
			ask: func(ctx context.Context) (*compute.Operation, error) {
				// Unless told, Google puts a part of it in every region.
				return a.Networks.Insert(a.project, &compute.Network{Name: name, Description: text, ForceSendFields: []string{"AutoCreateSubnetworks"},
					RoutingConfig: &compute.NetworkRoutingConfig{RoutingMode: "REGIONAL"}}).Context(ctx).Do()
			}})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("subnet"), nil
	},
	"subnet": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		wanted := op.Params.Subnets
		if len(wanted) == 0 {
			wanted = []contract.SubnetParams{{Range: op.Params.Range, Location: op.Params.Location}}
		}
		if op.State.Index >= len(wanted) {
			return steps.Go("result"), nil
		}
		one, network := wanted[op.State.Index], op.Resource(contract.TypeNetwork, mainRole)
		one.Location = cmp.Or(one.Location, op.Params.Location)
		wait, err := makeSubnet(ctx, a, op, named(op.Params.Name, maxName), op.Params.Name, one, op.Params.Labels)
		if wait != nil || err != nil {
			return early(op, steps.OrWait(wait), err, network)
		}
		op.State.Index++
		return steps.Go("subnet"), nil
	},
	"result": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		network := op.Resource(contract.TypeNetwork, mainRole)
		out, err := fullNetwork(ctx, a, network.Ref)
		if err == nil && len(out.Subnets) < max(len(op.Params.Subnets), 1) {
			return waiting("Waiting for the network"), nil
		}
		return early(op, steps.Finish(out), err, network)
	},
})

// planned checks what was asked before anything is made, and says in which
// region it goes.
func planned(ctx context.Context, a account, op *wiring) (string, error) {
	if op.Params.Name == "" {
		return "", protocol.Invalid("name", "The network needs a name.")
	}
	whole, err := cidr("range", op.Params.Range)
	if err != nil {
		return "", err
	}
	r, _, err := a.resolve(ctx, "location", op.Params.Location)
	if err != nil {
		return "", err
	}
	for _, one := range op.Params.Subnets {
		part, err := cidr("subnets", one.Range)
		if err != nil {
			return "", err
		}
		if !whole.Contains(part.Addr()) || part.Bits() < whole.Bits() {
			return "", protocol.Invalid("subnets", "%s is not inside %s.", one.Range, op.Params.Range)
		}
		if one.Location != "" && regionOf(one.Location) != r.name {
			return "", protocol.Invalid("subnets", "This network is in one region, and %s is not in %s.", one.Location, r.name)
		}
		if _, _, err := a.resolve(ctx, "subnets", cmp.Or(one.Location, r.name)); err != nil {
			return "", err
		}
	}
	return r.name, nil
}

// makeSubnet makes a part of the network and ties it to one zone. For Google a
// part covers the whole region, and it bills what servers of one cluster send
// each other from one zone to another: written down here, the zone is the same
// for all of them.
func makeSubnet[P any](ctx context.Context, a account, op *steps.Op[P, state], network, title string, one contract.SubnetParams, more contract.Labels) (*steps.Next, error) {
	r, zone, err := a.resolve(ctx, "location", one.Location)
	if err != nil {
		return nil, err
	}
	if zone == "" {
		if len(r.zones) == 0 || !r.up {
			return nil, protocol.Errorf(protocol.Capacity, "Google Cloud has no zone open in %s right now.", r.name)
		}
		zone = r.zones[0]
	}
	role := subnetRole(one.Range)
	text, err := described(title, op.Labels(role, more), placeMark, zone)
	if err != nil {
		return nil, err
	}
	name := named(network, maxName-9) + "-" + hash(one.Range, 8)
	return create(ctx, op, making{kind: contract.TypeSubnet, role: role, title: title, name: name, place: r.name, doing: "Making the subnet",
		get: func(ctx context.Context) (thing, error) {
			s, err := a.Subnetworks.Get(a.project, r.name, name).Context(ctx).Do()
			if err != nil {
				return thing{}, said(err)
			}
			return ofSubnet(s), nil
		},
		ask: func(ctx context.Context) (*compute.Operation, error) {
			return a.Subnetworks.Insert(a.project, r.name, &compute.Subnetwork{Name: name, Description: text, IpCidrRange: one.Range,
				Network: a.global("networks", network)}).Context(ctx).Do()
		}})
}

// global and zonal write the link to a thing from its name.
func (a account) global(kind, name string) string {
	return "projects/" + a.project + "/global/" + kind + "/" + name
}

func (a account) zonal(zone, kind, name string) string {
	return "projects/" + a.project + "/zones/" + zone + "/" + kind + "/" + name
}

// deleteNetwork takes its subnets with it, and only once no server is left.
var deleteNetwork = one(func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
	n, err := byID(ctx, op.Params.Ref, "network", a.networks, ofNetwork)
	if protocol.Is(err, protocol.NotFound) {
		return steps.Finish(nil), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	var subnets []*compute.Subnetwork
	var servers []*compute.Instance
	if err := module.Together(ctx, module.Into(&subnets, a.subnets), module.Into(&servers, a.servers)); err != nil {
		return steps.Next{}, err
	}
	if len(inside(n, servers)) > 0 {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "A server is still connected to the network.").After(2 * pace)
	}
	if err := a.unguarded(ctx, n); err != nil {
		return steps.Next{}, err
	}
	left := parts(n, subnets)
	for _, s := range left {
		if err := going(&op.State, func() (*compute.Operation, error) {
			return a.Subnetworks.Delete(a.project, last(s.Region), digits(s.Id)).Context(ctx).Do()
		}); err != nil {
			return steps.Next{}, err
		}
	}
	if len(left) == 0 {
		err = a.dropNetwork(ctx, &op.State, n)
	}
	return working(op, "Deleting the network"), err
})

// dropNetwork says what holds a network back: a rule of a firewall is not
// deleted with it, and Google would only answer that it is in use.
func (a account) dropNetwork(ctx context.Context, s *state, n *compute.Network) error {
	if err := a.unguarded(ctx, n); err != nil {
		return err
	}
	return going(s, func() (*compute.Operation, error) {
		return a.Networks.Delete(a.project, digits(n.Id)).Context(ctx).Do()
	})
}

func (a account) unguarded(ctx context.Context, n *compute.Network) error {
	all, err := a.walls(ctx)
	if err != nil {
		return err
	}
	inIt := slices.DeleteFunc(all, func(f *compute.Firewall) bool { return path(f.Network) != path(n.SelfLink) })
	if len(inIt) == 0 {
		return nil
	}
	first := slices.IndexFunc(inIt, anchored)
	return protocol.Errorf(protocol.Conflict, "The firewall %s is still in the network.", ofWall(inIt[max(first, 0)]).title).After(2 * pace)
}

// going asks for something to go. What is already gone is fine, and what
// something else still uses is asked again on the next round.
func going(s *state, ask func() (*compute.Operation, error)) error {
	err := s.begun(ask())
	if c := code(err); c == inUse || c == alsoInUse || c == notReady {
		return nil
	}
	return module.Gone(err)
}

var addSubnet = one(func(ctx context.Context, a account, op *steps.Op[contract.ChangeSubnetParams, state]) (steps.Next, error) {
	p := op.Params.Subnet
	if _, err := cidr("range", p.Range); err != nil {
		return steps.Next{}, err
	}
	n, err := byID(ctx, op.Params.Ref, "network", a.networks, ofNetwork)
	if err != nil {
		return steps.Next{}, err
	}
	t := ofNetwork(n)
	p.Location = cmp.Or(p.Location, t.region)
	if t.region != "" && regionOf(p.Location) != t.region {
		return steps.Next{}, protocol.Invalid("location", "This network is in %s, and %s is not.", t.region, p.Location)
	}
	wait, err := makeSubnet(ctx, a, op, n.Name, t.title, p, nil)
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	out, err := fullNetwork(ctx, a, t.ref())
	if err == nil && !slices.ContainsFunc(out.Subnets, func(s contract.Subnet) bool { return s.Range == p.Range }) {
		return waiting("Waiting for the subnet"), nil
	}
	return steps.Finish(out), err
})

var deleteSubnet = one(func(ctx context.Context, a account, op *steps.Op[contract.ChangeSubnetParams, state]) (steps.Next, error) {
	n, err := byID(ctx, op.Params.Ref, "network", a.networks, ofNetwork)
	if err != nil {
		return steps.Next{}, err
	}
	var subnets []*compute.Subnetwork
	var servers []*compute.Instance
	if err := module.Together(ctx, module.Into(&subnets, a.subnets), module.Into(&servers, a.servers)); err != nil {
		return steps.Next{}, err
	}
	all := parts(n, subnets)
	at := slices.IndexFunc(all, func(s *compute.Subnetwork) bool { return s.IpCidrRange == op.Params.Subnet.Range })
	if at < 0 {
		return steps.Finish(toNetwork(n, subnets, servers)), nil
	}
	used := slices.DeleteFunc(servers, func(s *compute.Instance) bool {
		return !slices.ContainsFunc(s.NetworkInterfaces, func(i *compute.NetworkInterface) bool { return path(i.Subnetwork) == path(all[at].SelfLink) })
	})
	if len(used) > 0 {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "%s still has %s in this subnet.", ofNetwork(n).title, count(len(used)))
	}
	err = going(&op.State, func() (*compute.Operation, error) {
		return a.Subnetworks.Delete(a.project, last(all[at].Region), digits(all[at].Id)).Context(ctx).Do()
	})
	return working(op, "Deleting the subnet"), err
})

func count(servers int) string {
	if servers == 1 {
		return "a server"
	}
	return strconv.Itoa(servers) + " servers"
}

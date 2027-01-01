package openstack

import (
	"context"
	"net/netip"
	"regexp"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

type networkState struct {
	Region string `json:"region,omitempty"`
	// Public is the network a router leads to. Without one, servers have a
	// card on the public network themselves.
	Public string `json:"public,omitempty"`
	// Describes says whether the cloud keeps a description on everything.
	Describes bool `json:"describes,omitempty"`
	// Door asks for a security group.
	Door   bool `json:"door,omitempty"`
	Subnet int  `json:"subnet,omitempty"`
	Link   int  `json:"link,omitempty"`
}

type networking = steps.Op[contract.CreateNetworkParams, networkState]

var createNetwork = flow("prepare", map[string]action[contract.CreateNetworkParams, networkState]{
	"prepare": prepareNetwork,
	"network": makeNetwork,
	"group":   makeGroup,
	"rules":   makeRules,
	"subnets": makeSubnets,
	"router":  makeRouter,
	"links":   linkSubnets,
	"result": func(ctx context.Context, a *account, op *networking) (steps.Next, error) {
		r := op.Resource(contract.TypeNetwork, mainRole)
		b, err := a.gather(ctx, op.State.Region, r.ID)
		if err != nil {
			return steps.Next{}, err
		}
		if b.network == nil || len(b.toNetwork().Subnets) < len(ranges(op.Params)) {
			return steps.Wait(pace, patient, "Waiting for the network", tooSlow("The network was not ready in time.")), nil
		}
		return steps.Finish(b.toNetwork()), nil
	},
})

func prepareNetwork(ctx context.Context, a *account, op *networking) (steps.Next, error) {
	p, st := &op.Params, &op.State
	if p.Name == "" {
		return steps.Next{}, protocol.Invalid("name", "The network needs a name.")
	}
	for _, r := range ranges(*p) {
		if err := cidr(r); err != nil {
			return steps.Next{}, err
		}
	}
	var err error
	if st.Region, err = a.resolve(p.Location); err != nil {
		return steps.Next{}, err
	}
	s, err := a.survey(ctx, st.Region)
	if err != nil {
		return steps.Next{}, err
	}
	w, err := a.reach(s)
	if err != nil {
		return steps.Next{}, err
	}
	st.Describes = s.has[hasDescriptions]
	if w.mode == floating {
		st.Public = w.network.ID
		for _, r := range ranges(*p) {
			if err := apart(r, s.ranges(w.network.ID)); err != nil {
				return steps.Next{}, err
			}
		}
	}
	// What is too long to be written is said before anything is made.
	if _, err := text(st.Describes, p.Name, op.Labels(mainRole, p.Labels)); err != nil {
		return steps.Next{}, err
	}
	if st.Door, err = a.door(ctx, s, mine(op, mainRole)); err != nil {
		return steps.Next{}, err
	}
	return steps.Go("network"), nil
}

// ranges are the subnets to make. One without a range of its own takes the
// network's: the cloud does not choose for it.
func ranges(p contract.CreateNetworkParams) []string {
	out := []string{}
	for _, s := range p.Subnets {
		r := s.Range
		if r == "" {
			r = p.Range
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		out = append(out, p.Range)
	}
	return out
}

func cidr(text string) error {
	if p, err := netip.ParsePrefix(text); err != nil || !p.Addr().Is4() || p != p.Masked() {
		return protocol.Invalid("range", "%q is not a network range.", text)
	}
	return nil
}

func overlaps() error {
	return protocol.Invalid("range", "This range overlaps the public network of the cloud. Choose another one.")
}

func apart(text string, public []netip.Prefix) error {
	own := netip.MustParsePrefix(text)
	for _, p := range public {
		if p.Overlaps(own) {
			return overlaps()
		}
	}
	return nil
}

func makeNetwork(ctx context.Context, a *account, op *networking) (steps.Next, error) {
	region, p := op.State.Region, op.Params
	_, wait, err := op.Create(ctx, steps.Creation{
		Type: contract.TypeNetwork, Role: mainRole, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			all, err := a.Networks(ctx, region)
			if err != nil {
				return nil, err
			}
			own := all[:0]
			for _, n := range all {
				if a.own(n) {
					own = append(own, n)
				}
			}
			return pick(own, mine(op, mainRole), p.Name, region, ofNetwork)
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			t, err := text(op.State.Describes, p.Name, op.Labels(mainRole, p.Labels))
			if err != nil {
				return nil, err
			}
			n, err := a.CreateNetworkAs(ctx, region, t)
			return made(n, err, region, ofNetwork)
		},
	})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	if !op.State.Door {
		return steps.Go("subnets"), nil
	}
	return steps.Go("group"), nil
}

func subnetRole(cidr string) string { return "subnet-" + cidr }

func makeSubnets(ctx context.Context, a *account, op *networking) (steps.Next, error) {
	network, all := op.Resource(contract.TypeNetwork, mainRole), ranges(op.Params)
	if op.State.Subnet >= len(all) {
		if op.State.Public == "" {
			return steps.Go("result"), nil
		}
		return steps.Go("router"), nil
	}
	wait, err := makeSubnet(ctx, a, op, bundleText{op.State.Describes, op.Params.Name, network.ID}, op.State.Region, all[op.State.Subnet], op.State.Public != "")
	if err != nil {
		return shown(op, network, err)
	}
	if wait != nil {
		return *wait, nil
	}
	op.State.Subnet++
	return steps.Go("subnets"), nil
}

// bundleText is what the parts of a network have written on them.
type bundleText struct {
	describes bool
	name      string
	network   string
}

func (b bundleText) of(l contract.Labels) (cloud.Text, error) {
	l[labelNetwork] = b.network
	return text(b.describes, b.name, l)
}

func makeSubnet[P, S any](ctx context.Context, a *account, op *steps.Op[P, S], b bundleText, region, cidr string, gateway bool) (*steps.Next, error) {
	role := subnetRole(cidr)
	_, wait, err := op.Create(ctx, steps.Creation{
		Type: contract.TypeSubnet, Role: role, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			all, err := a.Subnets(ctx, region)
			if err != nil {
				return nil, err
			}
			for _, n := range all {
				if n.NetworkID == b.network && n.CIDR == cidr {
					return made(n, nil, region, ofSubnet)
				}
			}
			return nil, nil
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			t, err := b.of(op.Labels(role, nil))
			if err != nil {
				return nil, err
			}
			names, err := a.nameServers(ctx, region)
			if err != nil {
				return nil, err
			}
			n, err := a.CreateSubnetAs(ctx, region, b.network, t, cidr, gateway, names)
			return made(n, err, region, ofSubnet)
		},
	})
	return wait, err
}

// nameServers are for a private network, which on many clouds has none of its
// own, or some that know only the names inside.
func (a *account) nameServers(ctx context.Context, region string) ([]string, error) {
	s := site{}
	err := module.Together(ctx,
		func(ctx context.Context) (err error) { s.networks, err = a.Networks(ctx, region); return err },
		func(ctx context.Context) (err error) { s.subnets, err = a.Subnets(ctx, region); return err })
	return s.nameServers(), err
}

func makeRouter(ctx context.Context, a *account, op *networking) (steps.Next, error) {
	region, network := op.State.Region, op.Resource(contract.TypeNetwork, mainRole)
	_, wait, err := op.Create(ctx, steps.Creation{
		Type: contract.TypeGateway, Role: mainRole, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			all, err := a.Routers(ctx, region)
			if err != nil {
				return nil, err
			}
			return pick(all, mine(op, mainRole), "", region, ofRouter)
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			t, err := bundleText{op.State.Describes, op.Params.Name, network.ID}.of(op.Labels(mainRole, nil))
			if err != nil {
				return nil, err
			}
			r, err := a.CreateRouter(ctx, region, op.State.Public, t)
			return made(r, spent(err), region, ofRouter)
		},
	})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("links"), nil
}

var (
	noAddress   = regexp.MustCompile(`(?i)no more ip addresses|unable to find any ip address`)
	linked      = regexp.MustCompile(`(?i)already has a port on subnet`)
	overlapping = regexp.MustCompile(`(?i)overlaps with`)
)

// spent is a public network without a free address, which waiting does not
// change.
func spent(err error) error {
	if says(err, noAddress) {
		return protocol.Errorf(protocol.Capacity, "The public network of this cloud has no free address left. Ask whoever runs the cloud, or give back one that is not used.")
	}
	return err
}

func linkSubnets(ctx context.Context, a *account, op *networking) (steps.Next, error) {
	all, router := ranges(op.Params), op.Resource(contract.TypeGateway, mainRole)
	if op.State.Link >= len(all) {
		return steps.Go("result"), nil
	}
	subnet := op.Resource(contract.TypeSubnet, subnetRole(all[op.State.Link]))
	if err := a.join(ctx, op.State.Region, router.ID, subnet.ID); err != nil {
		for _, r := range []*contract.Resource{router, subnet} {
			if next, err := shown(op, r, err); err == nil {
				return next, nil
			}
		}
		return steps.Next{}, err
	}
	op.State.Link++
	return steps.Go("links"), nil
}

// join puts a subnet behind a router. The cloud keeps no text on that, and
// refuses a second time, so asking again makes nothing twice.
func (a *account) join(ctx context.Context, region, router, subnet string) error {
	switch err := a.Join(ctx, region, router, subnet); {
	case says(err, linked):
		return nil
	case says(err, overlapping):
		return overlaps()
	default:
		return err
	}
}

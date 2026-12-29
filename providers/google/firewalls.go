package google

import (
	"context"
	"slices"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

func behind(s *compute.Instance, tag string) bool {
	return s.Tags != nil && slices.Contains(s.Tags.Items, tag)
}

func toFirewall(anchor *compute.Firewall, all []*compute.Firewall, servers []*compute.Instance) contract.Firewall {
	t := ofWall(anchor)
	out := contract.Firewall{Ref: t.ref(), Name: t.title, Rules: spoken(anchor, all), Labels: t.shown(), Servers: []string{}}
	for _, s := range inside(&compute.Network{SelfLink: anchor.Network}, servers) {
		if behind(s, anchor.Name) {
			out.Servers = append(out.Servers, digits(s.Id))
		}
	}
	return out
}

func listFirewalls(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.FirewallsResult, error) {
	out := contract.FirewallsResult{Firewalls: []contract.Firewall{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	var all []*compute.Firewall
	var servers []*compute.Instance
	err = module.Together(ctx, module.Into(&all, a.walls), module.Into(&servers, a.servers))
	for _, f := range all {
		if err == nil && anchored(f) && ofWall(f).carries(p.Labels) {
			out.Firewalls = append(out.Firewalls, toFirewall(f, all, servers))
		}
	}
	return out, err
}

// anchor finds a firewall. A rule Flui did not make is not one.
func (a account) anchor(ctx context.Context, ref contract.Ref) (*compute.Firewall, error) {
	f, err := byID(ctx, ref, "firewall", a.walls, ofWall)
	if err == nil && !anchored(f) {
		return nil, missing("firewall")
	}
	return f, err
}

func (a account) fullFirewall(ctx context.Context, anchor *compute.Firewall) (contract.Firewall, error) {
	var all []*compute.Firewall
	var servers []*compute.Instance
	err := module.Together(ctx, module.Into(&all, a.walls), module.Into(&servers, a.servers))
	return toFirewall(anchor, all, servers), err
}

func getFirewall(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Firewall, error) {
	a, err := open(c)
	if err != nil {
		return contract.Firewall{}, err
	}
	f, err := a.anchor(ctx, p.Ref)
	if err != nil {
		return contract.Firewall{}, err
	}
	return a.fullFirewall(ctx, f)
}

type guarding = steps.Op[contract.CreateFirewallParams, state]

// createFirewall needs a network: at Google every rule is inside one.
var createFirewall = flow("make", map[string]action[contract.CreateFirewallParams]{
	"make": func(ctx context.Context, a account, op *guarding) (steps.Next, error) {
		p := &op.Params
		if p.Name == "" {
			return steps.Next{}, protocol.Invalid("name", "The firewall needs a name.")
		}
		if p.Network == nil {
			return steps.Next{}, protocol.Invalid("network", "At Google Cloud a firewall belongs to a private network. Say which one.")
		}
		if _, err := ruled(&compute.Firewall{}, p.Rules); err != nil {
			return steps.Next{}, err
		}
		n, err := byID(ctx, *p.Network, "network", a.networks, ofNetwork)
		if err != nil {
			return steps.Next{}, err
		}
		where := ofNetwork(n).region
		text, err := described(p.Name, op.Labels(mainRole, p.Labels), placeMark, where)
		if err != nil {
			return steps.Next{}, err
		}
		name := named(p.Name, maxTag)
		wait, err := create(ctx, op, making{kind: contract.TypeFirewall, role: mainRole, title: p.Name, name: name, place: where, doing: "Making the firewall",
			get: func(ctx context.Context) (thing, error) {
				f, err := a.Firewalls.Get(a.project, name).Context(ctx).Do()
				if err != nil {
					return thing{}, said(err)
				}
				return ofWall(f), nil
			},
			// Turned on by mistake it closes what is closed anyway.
			ask: func(ctx context.Context) (*compute.Operation, error) {
				return a.Firewalls.Insert(a.project, &compute.Firewall{Name: name, Description: text, Network: n.SelfLink, Direction: inward, Disabled: true, Priority: shutLast,
					TargetTags: []string{name}, SourceRanges: []string{anywhere}, Denied: []*compute.FirewallDenied{{IPProtocol: "all"}}}).Context(ctx).Do()
			}})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("rules"), nil
	},
	"rules": func(ctx context.Context, a account, op *guarding) (steps.Next, error) {
		made := op.Resource(contract.TypeFirewall, mainRole)
		next, err := settleRules(ctx, a, op, made.Ref, op.Params.Rules)
		return early(op, next, err, made)
	},
})

func settleRules[P any](ctx context.Context, a account, op *steps.Op[P, state], ref contract.Ref, rules []contract.Rule) (steps.Next, error) {
	f, err := a.anchor(ctx, ref)
	if err != nil {
		return steps.Next{}, err
	}
	done, err := a.ruling(ctx, &op.State, f, rules)
	if err != nil || !done {
		return working(op, "Setting the rules"), err
	}
	out, err := a.fullFirewall(ctx, f)
	return steps.Finish(out), err
}

var setRules = one(func(ctx context.Context, a account, op *steps.Op[contract.SetRulesParams, state]) (steps.Next, error) {
	return settleRules(ctx, a, op, op.Params.Ref, op.Params.Rules)
})

// guard puts a firewall in front of servers or takes it away. Without any,
// nothing gets in.
func guard(on bool) protocol.Handler {
	return one(func(ctx context.Context, a account, op *steps.Op[contract.FirewallServersParams, state]) (steps.Next, error) {
		f, err := a.anchor(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		changed := false
		for _, ref := range op.Params.Servers {
			did, err := a.guardOne(ctx, &op.State, ref, f, on)
			if err != nil {
				return steps.Next{}, err
			}
			changed = changed || did
		}
		if changed {
			return working(op, "Changing the firewall of the servers"), nil
		}
		out, err := a.fullFirewall(ctx, f)
		return steps.Finish(out), err
	})
}

func (a account) guardOne(ctx context.Context, s *state, ref contract.Ref, f *compute.Firewall, on bool) (bool, error) {
	i, err := byID(ctx, ref, "server", a.servers, ofServer)
	if protocol.Is(err, protocol.NotFound) && !on {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if len(inside(&compute.Network{SelfLink: f.Network}, []*compute.Instance{i})) == 0 {
		return false, protocol.Invalid("servers", "%s is in another network than the firewall.", ofServer(i).title)
	}
	if behind(i, f.Name) == on {
		return false, nil
	}
	tags := &compute.Tags{}
	if i.Tags != nil {
		tags.Fingerprint, tags.Items = i.Tags.Fingerprint, slices.Clone(i.Tags.Items)
	}
	if on {
		tags.Items = append(tags.Items, f.Name)
	} else {
		tags.Items = slices.DeleteFunc(tags.Items, func(t string) bool { return t == f.Name })
	}
	return true, s.begun(a.Instances.SetTags(a.project, last(i.Zone), digits(i.Id), tags).Context(ctx).Do())
}

// dropFirewall takes away the rules and then what holds them together.
func (a account) dropFirewall(ctx context.Context, s *state, anchor *compute.Firewall) error {
	all, err := a.walls(ctx)
	if err != nil {
		return err
	}
	left := slices.DeleteFunc(all, func(f *compute.Firewall) bool { return !belongs(f, anchor) })
	for _, f := range left {
		if err := a.unruling(ctx, s, f); err != nil {
			return err
		}
	}
	if len(left) > 0 {
		return nil
	}
	return a.unruling(ctx, s, anchor)
}

var deleteFirewall = one(func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
	f, err := a.anchor(ctx, op.Params.Ref)
	if protocol.Is(err, protocol.NotFound) {
		return steps.Finish(nil), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	full, err := a.fullFirewall(ctx, f)
	if err != nil {
		return steps.Next{}, err
	}
	if len(full.Servers) > 0 {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "The firewall %s still protects %s.", full.Name, count(len(full.Servers)))
	}
	return working(op, "Deleting the firewall"), a.dropFirewall(ctx, &op.State, f)
})

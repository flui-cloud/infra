package vultr

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

func (a account) group(ctx context.Context, id string) (*govultr.FirewallGroup, error) {
	return one(ctx, id, "firewall", a.FirewallGroup.Get)
}

func (a account) groupRules(ctx context.Context, id string) ([]govultr.FirewallRule, error) {
	if !aUUID.MatchString(id) {
		return nil, missing("firewall")
	}
	return every(ctx, func(ctx context.Context, o *govultr.ListOptions) ([]govultr.FirewallRule, *govultr.Meta, *http.Response, error) {
		return a.FirewallRule.List(ctx, id, o)
	})
}

// behind are the servers a firewall protects.
func (a account) behind(ctx context.Context, id string) ([]string, error) {
	servers, err := a.instances(ctx)
	return protected(servers, id), err
}

func protected(servers []govultr.Instance, group string) []string {
	out := []string{}
	for _, i := range servers {
		if i.FirewallGroupID == group {
			out = append(out, i.ID)
		}
	}
	return out
}

func (a account) firewall(ctx context.Context, g *govultr.FirewallGroup, servers []govultr.Instance) (contract.Firewall, error) {
	name, labels := marked(g.Description)
	found, err := a.groupRules(ctx, g.ID)
	return contract.Firewall{Ref: at(g.ID, ""), Name: name, Rules: rules(found), Labels: labels, Servers: protected(servers, g.ID)}, err
}

func (a account) fullFirewall(ctx context.Context, id string) (contract.Firewall, error) {
	g, err := a.group(ctx, id)
	if err != nil {
		return contract.Firewall{}, err
	}
	servers, err := a.instances(ctx)
	if err != nil {
		return contract.Firewall{}, err
	}
	return a.firewall(ctx, g, servers)
}

func listFirewalls(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.FirewallsResult, error) {
	out := contract.FirewallsResult{Firewalls: []contract.Firewall{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	groups, err := every(ctx, a.FirewallGroup.List)
	if err != nil {
		return out, err
	}
	servers, err := a.instances(ctx)
	if err != nil {
		return out, err
	}
	for _, g := range groups {
		if _, labels := marked(g.Description); !module.Has(labels, p.Labels) {
			continue
		}
		f, err := a.firewall(ctx, &g, servers)
		if protocol.Is(err, protocol.NotFound) {
			continue
		}
		if err != nil {
			return out, err
		}
		out.Firewalls = append(out.Firewalls, f)
	}
	return out, nil
}

func getFirewall(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Firewall, error) {
	a, err := open(c)
	if err != nil {
		return contract.Firewall{}, err
	}
	_, id := module.Split(p.Ref)
	return a.fullFirewall(ctx, id)
}

type guarding = steps.Op[contract.CreateFirewallParams, none]

var createFirewall = flow("make", map[string]action[contract.CreateFirewallParams, none]{
	"make": func(ctx context.Context, a account, op *guarding) (steps.Next, error) {
		p := &op.Params
		if p.Name == "" {
			return steps.Next{}, protocol.Invalid("name", "The firewall needs a name.")
		}
		if _, err := lines(p.Rules); err != nil {
			return steps.Next{}, err
		}
		mark, err := text(p.Name, op.Labels(mainRole, p.Labels))
		if err != nil {
			return steps.Next{}, err
		}
		_, wait, err := makeOnce(ctx, a, op, firewallKind, mainRole, p.Name, func(ctx context.Context) (string, string, error) {
			g, err := asked(ctx, func(ctx context.Context) (*govultr.FirewallGroup, *http.Response, error) {
				return a.FirewallGroup.Create(ctx, &govultr.FirewallGroupReq{Description: mark})
			})
			if err != nil {
				return "", "", err
			}
			return g.ID, "", nil
		})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("rules"), nil
	},
	"rules": func(ctx context.Context, a account, op *guarding) (steps.Next, error) {
		made := op.Resource(contract.TypeFirewall, mainRole)
		next, err := settleRules(ctx, a, made.ID, op.Params.Rules)
		return early(op, next, err, made)
	},
})

const (
	// maxLines is Vultr's limit. The counts its library has for a firewall are
	// never in the answers.
	maxLines = 50
	// between is the wait after a rule: Vultr takes them one by one.
	between     = 50 * time.Millisecond
	rulesWithin = 5 * time.Minute
)

// settleRules makes one change, and says it is done when there is none left.
// What is missing comes before what is not wanted: cut short in between, the
// servers can still be reached and are never without a rule.
func settleRules(ctx context.Context, a account, id string, asked []contract.Rule) (steps.Next, error) {
	wanted, err := lines(asked)
	if err != nil {
		return steps.Next{}, err
	}
	if len(wanted) > maxLines {
		return steps.Next{}, protocol.Invalid("rules", "These rules are %d at Vultr, one for every range of addresses, and a firewall takes %d.", len(wanted), maxLines)
	}
	have, err := a.groupRules(ctx, id)
	if err != nil {
		return steps.Next{}, err
	}
	did, err := a.changeRule(ctx, id, wanted, have)
	if err != nil {
		return steps.Next{}, err
	}
	if did {
		return steps.Wait(between, rulesWithin, "Setting the rules", protocol.Errorf(protocol.Unavailable, "The rules were not in place in time.")), nil
	}
	out, err := a.fullFirewall(ctx, id)
	return steps.Finish(out), err
}

// changeRule adds the first rule that is missing, or takes away the first one
// too many. A note that changed is left as it is: Vultr cannot edit a rule, and
// taking it away to add it again would close the door for a moment. A full
// firewall gives up one rule at a time to make room for the next.
func (a account) changeRule(ctx context.Context, id string, wanted map[line]string, have []govultr.FirewallRule) (bool, error) {
	there, extra := map[line]bool{}, 0
	for _, r := range have {
		l := lineOf(r)
		there[l] = true
		if _, keep := wanted[l]; !keep {
			extra = r.ID
		}
	}
	remove := func() (bool, error) {
		return true, module.Gone(told(ctx, func(ctx context.Context) error { return a.FirewallRule.Delete(ctx, id, extra) }))
	}
	if extra != 0 && len(have) >= maxLines {
		return remove()
	}
	order := slices.SortedFunc(maps.Keys(wanted), func(x, y line) int {
		return strings.Compare(x.protocol+x.port+x.peer, y.protocol+y.port+y.peer)
	})
	for _, l := range order {
		if !there[l] {
			_, err := asked(ctx, func(ctx context.Context) (*govultr.FirewallRule, *http.Response, error) {
				return a.FirewallRule.Create(ctx, id, request(l, wanted[l]))
			})
			return true, err
		}
	}
	if extra != 0 {
		return remove()
	}
	return false, nil
}

var setRules = flow("do", map[string]action[contract.SetRulesParams, none]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.SetRulesParams, none]) (steps.Next, error) {
		_, id := module.Split(op.Params.Ref)
		return settleRules(ctx, a, id, op.Params.Rules)
	},
})

// noGroup is what takes a server out of its firewall.
const noGroup = "0"

// guard puts a firewall on servers or takes it off. A server has one at most.
func guard(on bool) protocol.Handler {
	return flow("do", map[string]action[contract.FirewallServersParams, none]{
		"do": func(ctx context.Context, a account, op *steps.Op[contract.FirewallServersParams, none]) (steps.Next, error) {
			_, id := module.Split(op.Params.Ref)
			have, err := a.groupRules(ctx, id)
			if err != nil {
				return steps.Next{}, err
			}
			if on && len(have) == 0 {
				return steps.Next{}, protocol.Errorf(protocol.Conflict, "This firewall has no rules, and Vultr would let everything in. Set its rules first.")
			}
			for _, ref := range op.Params.Servers {
				did, err := a.guardOne(ctx, ref, id, on)
				if err != nil {
					return steps.Next{}, err
				}
				if did {
					return waiting("Changing the firewall of the servers", "The firewall of the servers was not changed in time."), nil
				}
			}
			out, err := a.fullFirewall(ctx, id)
			return steps.Finish(out), err
		},
	})
}

// guardOne says whether it had to change the server. It sends the tags along:
// Vultr would drop them otherwise.
func (a account) guardOne(ctx context.Context, ref contract.Ref, group string, on bool) (bool, error) {
	_, id := module.Split(ref)
	i, err := a.instance(ctx, id)
	if protocol.Is(err, protocol.NotFound) && !on {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	to := group
	switch {
	case on && i.FirewallGroupID == group, !on && i.FirewallGroupID != group:
		return false, nil
	case on && i.FirewallGroupID != "":
		return false, protocol.Errorf(protocol.Conflict, "%s already has another firewall, and Vultr gives a server one at a time.", i.Label)
	case !on:
		to = noGroup
	}
	_, err = asked(ctx, func(ctx context.Context) (*govultr.Instance, *http.Response, error) {
		return a.Instance.Update(ctx, id, &govultr.InstanceUpdateReq{FirewallGroupID: to, Tags: append([]string{}, i.Tags...)})
	})
	return true, err
}

var deleteFirewall = deleting(firewallKind, "firewall", func(ctx context.Context, a account, t thing) error {
	behind, err := a.behind(ctx, t.ID)
	if err == nil && len(behind) > 0 {
		return protocol.Errorf(protocol.Conflict, "The firewall %s still protects %d servers, and they would be open to everybody without it.", t.Name, len(behind))
	}
	return err
})

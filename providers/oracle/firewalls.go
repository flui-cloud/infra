package oracle

import (
	"context"
	"slices"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// maxWalls is how many firewalls a server can be behind.
const maxWalls = 5

func (r region) fullFirewall(ctx context.Context, g core.NetworkSecurityGroup) (contract.Firewall, error) {
	t := r.ofWall(g)
	out := contract.Firewall{Ref: t.ref(), Name: t.name, Labels: t.labels, Servers: []string{}}
	var rules []core.SecurityRule
	var cards []core.NetworkSecurityGroupVnic
	err := module.Together(ctx, func(ctx context.Context) (err error) {
		rules, err = r.rules(ctx, t.id)
		return err
	}, func(ctx context.Context) (err error) {
		cards, err = r.behind(ctx, t.id)
		return err
	})
	for _, c := range cards {
		if id := value(c.ResourceId); !slices.Contains(out.Servers, id) {
			out.Servers = append(out.Servers, id)
		}
	}
	out.Rules = spoken(rules)
	return out, err
}

func listFirewalls(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.FirewallsResult, error) {
	out := contract.FirewallsResult{Firewalls: []contract.Firewall{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := everywhere(ctx, a, func(ctx context.Context, r region) ([]contract.Firewall, error) {
		all, err := r.walls(ctx)
		here := []contract.Firewall{}
		for _, g := range all {
			if !r.ofWall(g).carries(p.Labels) {
				continue
			}
			f, err := r.fullFirewall(ctx, g)
			if err != nil {
				return nil, err
			}
			here = append(here, f)
		}
		return here, err
	})
	out.Firewalls = append(out.Firewalls, found...)
	return out, err
}

func getFirewall(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Firewall, error) {
	a, err := open(c)
	if err != nil {
		return contract.Firewall{}, err
	}
	g, r, err := a.wall(ctx, p.Ref)
	if err != nil {
		return contract.Firewall{}, err
	}
	return r.fullFirewall(ctx, g)
}

type guarding = steps.Op[contract.CreateFirewallParams, state]

// createFirewall needs a network: at Oracle every firewall is inside one.
var createFirewall = creating("make", map[string]action[contract.CreateFirewallParams]{
	"make": func(ctx context.Context, a account, op *guarding) (steps.Next, error) {
		p := &op.Params
		if p.Name == "" {
			return steps.Next{}, protocol.Invalid("name", "The firewall needs a name.")
		}
		if p.Network == nil {
			return steps.Next{}, protocol.Invalid("network", "At Oracle Cloud a firewall belongs to a private network. Say which one.")
		}
		if _, err := lines(p.Rules); err != nil {
			return steps.Next{}, err
		}
		n, r, err := a.network(ctx, *p.Network)
		if err != nil {
			return steps.Next{}, err
		}
		_, wait, err := create(ctx, op, making{kind: contract.TypeFirewall, role: mainRole, name: p.Name, more: p.Labels, list: things(r.walls, r.ofWall),
			ask: func(ctx context.Context, tags map[string]string) (thing, error) {
				out, err := r.network.CreateNetworkSecurityGroup(ctx, core.CreateNetworkSecurityGroupRequest{OpcRetryToken: token(op, mainRole),
					CreateNetworkSecurityGroupDetails: core.CreateNetworkSecurityGroupDetails{CompartmentId: &r.compartment, VcnId: n.Id, DisplayName: &p.Name, FreeformTags: tags}})
				return r.ofWall(out.NetworkSecurityGroup), err
			}})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("rules"), nil
	},
	"rules": func(ctx context.Context, a account, op *guarding) (steps.Next, error) {
		made := op.Resource(contract.TypeFirewall, mainRole)
		next, err := settleRules(ctx, a, made.Ref, op.Params.Rules)
		return early(op, next, err, made)
	},
})

func settleRules(ctx context.Context, a account, ref contract.Ref, rules []contract.Rule) (steps.Next, error) {
	g, r, err := a.wall(ctx, ref)
	if err != nil {
		return steps.Next{}, err
	}
	if g.LifecycleState == core.NetworkSecurityGroupLifecycleStateProvisioning {
		return waiting("Waiting for the firewall"), nil
	}
	done, err := r.ruling(ctx, value(g.Id), rules)
	if err != nil || !done {
		return waiting("Setting the rules"), err
	}
	out, err := r.fullFirewall(ctx, g)
	return steps.Finish(out), err
}

var setRules = one(func(ctx context.Context, a account, op *steps.Op[contract.SetRulesParams, state]) (steps.Next, error) {
	return settleRules(ctx, a, op.Params.Ref, op.Params.Rules)
})

// guard puts a firewall in front of servers or takes it away. Without any,
// nothing gets in.
func guard(on bool) protocol.Handler {
	return one(func(ctx context.Context, a account, op *steps.Op[contract.FirewallServersParams, state]) (steps.Next, error) {
		g, r, err := a.wall(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		changed := false
		for _, ref := range op.Params.Servers {
			did, err := a.guardOne(ctx, r, ref, g, on)
			if err != nil {
				return steps.Next{}, err
			}
			changed = changed || did
		}
		if changed {
			return waiting("Changing the firewall of the servers"), nil
		}
		out, err := r.fullFirewall(ctx, g)
		return steps.Finish(out), err
	})
}

func (a account) guardOne(ctx context.Context, r region, ref contract.Ref, g core.NetworkSecurityGroup, on bool) (bool, error) {
	i, _, err := a.server(ctx, ref)
	if protocol.Is(err, protocol.NotFound) && !on {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	card, err := r.card(ctx, i)
	if err != nil {
		return false, err
	}
	if card == nil {
		return false, protocol.Errorf(protocol.Conflict, "%s has no network yet.", value(i.DisplayName)).After(pace)
	}
	if slices.Contains(card.NsgIds, value(g.Id)) == on {
		return false, nil
	}
	walls := append(slices.Clone(card.NsgIds), value(g.Id))
	if !on {
		walls = slices.DeleteFunc(walls, func(id string) bool { return id == value(g.Id) })
	}
	if len(walls) > maxWalls {
		return false, protocol.Errorf(protocol.Conflict, "%s is already behind %d firewalls, and Oracle Cloud takes no more.", value(i.DisplayName), maxWalls)
	}
	_, err = r.network.UpdateVnic(ctx, core.UpdateVnicRequest{VnicId: card.Id, UpdateVnicDetails: core.UpdateVnicDetails{NsgIds: append([]string{}, walls...)}})
	if code(said(err)) == relatedIsHidden {
		return false, protocol.Invalid("servers", "%s is in another network than the firewall.", value(i.DisplayName))
	}
	return true, said(err)
}

func (r region) dropFirewall(ctx context.Context, id string) error {
	_, err := r.network.DeleteNetworkSecurityGroup(ctx, core.DeleteNetworkSecurityGroupRequest{NetworkSecurityGroupId: &id})
	return going(err)
}

var deleteFirewall = one(func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
	g, r, err := a.wall(ctx, op.Params.Ref)
	if protocol.Is(err, protocol.NotFound) {
		return steps.Finish(nil), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	cards, err := r.behind(ctx, value(g.Id))
	if err != nil {
		return steps.Next{}, err
	}
	if len(cards) > 0 {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "The firewall %s still protects %s.", value(g.DisplayName), count(len(cards)))
	}
	return waiting("Deleting the firewall"), r.dropFirewall(ctx, value(g.Id))
})

package azure

import (
	"cmp"
	"context"
	"slices"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v13"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

func behind(c *armnetwork.Interface) string {
	return leaf(orNew(orNew(c.Properties).NetworkSecurityGroup).ID)
}

func toFirewall(g *armnetwork.SecurityGroup, cards []*armnetwork.Interface, servers []*armcompute.VirtualMachine) contract.Firewall {
	t := ofWall(g)
	out := contract.Firewall{Ref: t.ref(), Name: t.title, Rules: spoken(orNew(g.Properties).SecurityRules), Labels: t.labels, Servers: []string{}}
	for _, c := range cards {
		if id := holderOf(c, servers); id != "" && behind(c) == leaf(g.Name) {
			out.Servers = append(out.Servers, id)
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
	var all []*armnetwork.SecurityGroup
	var cards []*armnetwork.Interface
	var servers []*armcompute.VirtualMachine
	err = module.Together(ctx, module.Into(&all, a.allWalls), module.Into(&cards, a.allCards), module.Into(&servers, a.allServers))
	for _, g := range all {
		if err == nil && ofWall(g).carries(p.Labels) {
			out.Firewalls = append(out.Firewalls, toFirewall(g, cards, servers))
		}
	}
	return out, err
}

func (a account) fullFirewall(ctx context.Context, g *armnetwork.SecurityGroup) (contract.Firewall, error) {
	var cards []*armnetwork.Interface
	var servers []*armcompute.VirtualMachine
	err := module.Together(ctx, module.Into(&cards, a.allCards), module.Into(&servers, a.allServers))
	return toFirewall(g, cards, servers), err
}

func getFirewall(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Firewall, error) {
	a, err := open(c)
	if err != nil {
		return contract.Firewall{}, err
	}
	g, err := byRef(ctx, p.Ref, "firewall", a.wall, ofWall)
	if err != nil {
		return contract.Firewall{}, err
	}
	return a.fullFirewall(ctx, g)
}

type guarding = steps.Op[contract.CreateFirewallParams, state]

var createFirewall = creating("ready", map[string]action[contract.CreateFirewallParams]{
	"ready": func(ctx context.Context, a account, op *guarding) (steps.Next, error) {
		p := &op.Params
		if p.Name == "" {
			return steps.Next{}, protocol.Invalid("name", "The firewall needs a name.")
		}
		if _, err := lines(p.Rules); err != nil {
			return steps.Next{}, err
		}
		where := p.Location
		if p.Network != nil {
			n, err := byRef(ctx, *p.Network, "network", a.network, ofNetwork)
			if err != nil {
				return steps.Next{}, err
			}
			where = ofNetwork(n).region
		}
		op.State.Region = regionOf(where)
		if where == "" {
			return steps.Next{}, protocol.Invalid("network", "In Azure a firewall is in a region. Say which one, or for which network it is.")
		}
		return prepared("firewall", func(op *guarding) string { return op.State.Region })(ctx, a, op)
	},
	"firewall": func(ctx context.Context, a account, op *guarding) (steps.Next, error) {
		p := &op.Params
		name := named(p.Name)
		_, wait, err := create(ctx, op, making{kind: contract.TypeFirewall, role: mainRole, title: p.Name, name: name, place: op.State.Region, more: p.Labels, doing: "Making the firewall",
			get: seen(a.wall, ofWall, name),
			ask: func(ctx context.Context, tags map[string]*string) error {
				rules, err := lines(p.Rules)
				if err != nil {
					return err
				}
				_, err = a.walls.BeginCreateOrUpdate(ctx, a.group, name, armnetwork.SecurityGroup{Location: &op.State.Region, Tags: tags,
					Properties: &armnetwork.SecurityGroupPropertiesFormat{SecurityRules: order(rules)}}, nil)
				return err
			}})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		g, err := a.wall(ctx, name)
		if err != nil {
			return steps.Next{}, err
		}
		// One an earlier try made can have other rules.
		return a.ruling(ctx, g, p.Rules)
	},
})

// ruling writes all the rules in one go, so that there is no moment with half
// of them.
func (a account) ruling(ctx context.Context, g *armnetwork.SecurityGroup, rules []contract.Rule) (steps.Next, error) {
	wanted, err := lines(rules)
	if err != nil {
		return steps.Next{}, err
	}
	p := orNew(g.Properties)
	if s := ofWall(g).state; s != succeeded && s != failed {
		return waiting("Setting the rules"), nil
	}
	// After a change that failed Azure shows the rules that were asked, not the
	// ones it applies.
	if ofWall(g).state == succeeded && asOrdered(p.SecurityRules, wanted) {
		out, err := a.fullFirewall(ctx, g)
		return steps.Finish(out), err
	}
	_, err = a.walls.BeginCreateOrUpdate(ctx, a.group, value(g.Name), armnetwork.SecurityGroup{Location: g.Location, Tags: g.Tags,
		Properties: &armnetwork.SecurityGroupPropertiesFormat{SecurityRules: order(wanted)}}, nil)
	return waiting("Setting the rules"), said(err)
}

var setRules = one(func(ctx context.Context, a account, op *steps.Op[contract.SetRulesParams, state]) (steps.Next, error) {
	g, err := byRef(ctx, op.Params.Ref, "firewall", a.wall, ofWall)
	if err != nil {
		return steps.Next{}, err
	}
	return a.ruling(ctx, g, op.Params.Rules)
})

// guard puts a firewall in front of servers or takes it away. Without any,
// nothing gets in.
func guard(on bool) protocol.Handler {
	return one(func(ctx context.Context, a account, op *steps.Op[contract.FirewallServersParams, state]) (steps.Next, error) {
		g, err := byRef(ctx, op.Params.Ref, "firewall", a.wall, ofWall)
		if err != nil {
			return steps.Next{}, err
		}
		changed := false
		for _, ref := range op.Params.Servers {
			did, err := a.guardOne(ctx, ref, g, on)
			if err != nil {
				return steps.Next{}, err
			}
			changed = changed || did
		}
		if changed {
			return waiting("Changing the firewall of the servers"), nil
		}
		out, err := a.fullFirewall(ctx, g)
		return steps.Finish(out), err
	})
}

func (a account) guardOne(ctx context.Context, ref contract.Ref, g *armnetwork.SecurityGroup, on bool) (bool, error) {
	v, err := byRef(ctx, ref, "server", a.vm, ofServer)
	if protocol.Is(err, protocol.NotFound) && !on {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	server, wall := ofServer(v), ofWall(g)
	if server.region != wall.region {
		return false, protocol.Invalid("servers", "%s is in %s and the firewall in %s.", server.title, server.region, wall.region)
	}
	c, err := a.cardOf(ctx, v)
	if err != nil {
		return false, err
	}
	has, mine := behind(c), leaf(g.Name)
	switch {
	case !settled(c):
		return true, nil
	case (has == mine) == on && !undone(c):
		return false, nil
	case on && has != "" && has != mine:
		return false, protocol.Errorf(protocol.Conflict, "%s is already behind the firewall %s, and in Azure a server is behind one only.", server.title, has)
	}
	p := orNew(c.Properties)
	if !on && has == mine {
		p.NetworkSecurityGroup = nil
	}
	if on {
		p.NetworkSecurityGroup = &armnetwork.SecurityGroup{ID: cmp.Or(g.ID, a.link(linkWall, wall.name))}
	}
	return true, a.write(ctx, c)
}

func (a account) dropFirewall(ctx context.Context, t thing) error {
	if t.state == deleting {
		return nil
	}
	_, err := a.walls.BeginDelete(ctx, a.group, t.name, nil)
	return going(err)
}

var deleteFirewall = one(func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
	g, err := byRef(ctx, op.Params.Ref, "firewall", a.wall, ofWall)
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
	cards = slices.DeleteFunc(cards, func(c *armnetwork.Interface) bool { return behind(c) != leaf(g.Name) })
	if len(cards) > 0 {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "The firewall %s still protects %s.", ofWall(g).title, count(len(cards)))
	}
	return waiting("Deleting the firewall"), a.dropFirewall(ctx, ofWall(g))
})

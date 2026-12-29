package aws

import (
	"context"
	"net/url"
	"slices"
	"time"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// apply adds what is missing before it takes away what is not wanted: cut
// short in between, the servers can still be reached. It says whether there
// was nothing to do.
func apply(ctx context.Context, r aws.EC2Region, g aws.Group, wanted map[line]string) (bool, error) {
	have := linesOf(g)
	add, drop := without(wanted, have), without(have, wanted)
	if len(add) > 0 {
		return false, change(ctx, r, g.ID, "Authorize", add)
	}
	if len(drop) > 0 {
		return false, change(ctx, r, g.ID, "Revoke", drop)
	}
	renamed := map[line]string{}
	for l, note := range wanted {
		if have[l] != note {
			renamed[l] = note
		}
	}
	return len(renamed) == 0, change(ctx, r, g.ID, "Update", renamed)
}

func toFirewall(g aws.Group, region string, servers []aws.Instance) contract.Firewall {
	out := contract.Firewall{Ref: contract.Ref{ID: g.ID, Location: region}, Name: g.Name, Rules: rules(g), Labels: labels(g.Tags), Servers: []string{}}
	for _, i := range servers {
		for _, one := range i.Groups {
			if one.ID == g.ID {
				out.Servers = append(out.Servers, i.ID)
			}
		}
	}
	return out
}

func group(ctx context.Context, r aws.EC2Region, id string) (aws.Group, error) {
	return aws.Only(r.Groups(ctx, aws.Where("group-id", id)))
}

func listFirewalls(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.FirewallsResult, error) {
	out := contract.FirewallsResult{Firewalls: []contract.Firewall{}}
	found, err := inAll(ctx, c, func(ctx context.Context, r aws.EC2Region) ([]contract.Firewall, error) {
		groups, err := r.Groups(ctx, aws.Tagged(p.Labels)...)
		// Every network has one of these, and nobody asked for it.
		groups = slices.DeleteFunc(groups, func(g aws.Group) bool { return g.Name == "default" })
		if err != nil || len(groups) == 0 {
			return nil, err
		}
		servers, err := r.Instances(ctx)
		list := []contract.Firewall{}
		for _, g := range groups {
			list = append(list, toFirewall(g, r.Name, servers))
		}
		return list, err
	})
	out.Firewalls = append(out.Firewalls, found...)
	return out, err
}

func fullFirewall(ctx context.Context, r aws.EC2Region, g aws.Group) (contract.Firewall, error) {
	servers, err := r.Instances(ctx, aws.Where("instance.group-id", g.ID))
	return toFirewall(g, r.Name, servers), err
}

func getFirewall(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Firewall, error) {
	a, err := open(c)
	if err != nil {
		return contract.Firewall{}, err
	}
	g, r, err := where(ctx, a, p.Ref, group)
	if err != nil {
		return contract.Firewall{}, err
	}
	if r.Name == "" {
		return contract.Firewall{}, missing("firewall")
	}
	return fullFirewall(ctx, r, g)
}

type guarding = steps.Op[contract.CreateFirewallParams, none]

// createFirewall needs a network: at AWS a firewall is inside one.
var createFirewall = flow("make", map[string]action[contract.CreateFirewallParams, none]{
	"make": func(ctx context.Context, a account, op *guarding) (steps.Next, error) {
		if op.Params.Name == "" {
			return steps.Next{}, protocol.Invalid("name", "The firewall needs a name.")
		}
		if op.Params.Network == nil {
			return steps.Next{}, protocol.Invalid("network", "At AWS a firewall belongs to a private network. Say which one.")
		}
		if _, err := lines(op.Params.Rules); err != nil {
			return steps.Next{}, err
		}
		v, r, err := networkRegion(ctx, a, *op.Params.Network)
		if err != nil {
			return steps.Next{}, err
		}
		if r.Name == "" {
			return steps.Next{}, missing("network")
		}
		name := spoken(op.Params.Name)
		_, wait, err := op.Create(ctx, steps.Creation{Type: contract.TypeFirewall, Role: mainRole, Settle: settle,
			Find: func(ctx context.Context) (*contract.Resource, error) {
				in := func(ctx context.Context, f ...aws.Filter) ([]aws.Group, error) {
					return r.Groups(ctx, append(f, inNetwork(v.ID))...)
				}
				return findOne(ctx, name, mine(op, mainRole), in, func(g aws.Group) *contract.Resource {
					return resource(contract.TypeFirewall, g.ID, r.Name, g.Tags, time.Time{})
				})
			},
			Create: func(ctx context.Context) (*contract.Resource, error) {
				p := url.Values{"GroupName": {name}, "GroupDescription": {"Made by Flui"}, "VpcId": {v.ID}}
				tag(p, "security-group", name, op.Labels(mainRole, op.Params.Labels), true)
				var made aws.Group
				err := r.Do(ctx, "CreateSecurityGroup", p, &made)
				return &contract.Resource{Ref: contract.Ref{ID: made.ID, Location: r.Name}, Name: name}, err
			}})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("rules"), nil
	},
	"rules": func(ctx context.Context, a account, op *guarding) (steps.Next, error) {
		made := op.Resource(contract.TypeFirewall, mainRole)
		next, err := settleRules(ctx, a.in(made.Location), made.ID, op.Params.Rules)
		return early(op, next, err, made)
	},
})

func settleRules(ctx context.Context, r aws.EC2Region, id string, rules []contract.Rule) (steps.Next, error) {
	wanted, err := lines(rules)
	if err != nil {
		return steps.Next{}, err
	}
	g, err := group(ctx, r, id)
	if err != nil {
		return steps.Next{}, err
	}
	same, err := apply(ctx, r, g, wanted)
	if err != nil {
		// Another try got there first, and the next round will see it.
		if err = already(err, "InvalidPermission.Duplicate"); err != nil {
			return steps.Next{}, err
		}
	}
	if !same {
		return waiting("Setting the rules", "The rules were not in place in time."), nil
	}
	out, err := fullFirewall(ctx, r, g)
	return steps.Finish(out), err
}

var setRules = flow("do", map[string]action[contract.SetRulesParams, none]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.SetRulesParams, none]) (steps.Next, error) {
		g, r, err := where(ctx, a, op.Params.Ref, group)
		if err != nil {
			return steps.Next{}, err
		}
		if r.Name == "" {
			return steps.Next{}, missing("firewall")
		}
		return settleRules(ctx, r, g.ID, op.Params.Rules)
	},
})

// guard puts a firewall on servers or takes it off. A server always has one:
// the network's own, which lets nothing in, stands in when no other is left.
func guard(on bool) protocol.Handler {
	return flow("do", map[string]action[contract.FirewallServersParams, none]{
		"do": func(ctx context.Context, a account, op *steps.Op[contract.FirewallServersParams, none]) (steps.Next, error) {
			g, r, err := where(ctx, a, op.Params.Ref, group)
			if err != nil {
				return steps.Next{}, err
			}
			if r.Name == "" {
				return steps.Next{}, missing("firewall")
			}
			own, err := aws.Only(r.Groups(ctx, inNetwork(g.Network), aws.Where("group-name", "default")))
			if err != nil {
				return steps.Next{}, err
			}
			for _, ref := range op.Params.Servers {
				if err := guardOne(ctx, r, ref, g, own.ID, on); err != nil {
					return steps.Next{}, err
				}
			}
			out, err := fullFirewall(ctx, r, g)
			return steps.Finish(out), err
		},
	})
}

func guardOne(ctx context.Context, r aws.EC2Region, ref contract.Ref, g aws.Group, own string, on bool) error {
	_, id := module.Split(ref)
	i, err := instance(ctx, r, id)
	if protocol.Is(err, protocol.NotFound) && !on {
		return nil
	}
	if err != nil {
		return err
	}
	if i.Network != g.Network {
		return protocol.Invalid("servers", "%s is in another network than the firewall.", i.Tags.Map()[nameTag])
	}
	return protect(ctx, r, i, g.ID, own, on)
}

// protect changes which firewalls a server has, when they are not the right
// ones already.
func protect(ctx context.Context, r aws.EC2Region, i aws.Instance, group, own string, on bool) error {
	wanted, have := []string{}, []string{}
	for _, one := range i.Groups {
		have = append(have, one.ID)
		if one.ID != group && one.ID != own {
			wanted = append(wanted, one.ID)
		}
	}
	if on {
		wanted = append(wanted, group)
	}
	if len(wanted) == 0 {
		wanted = []string{own}
	}
	slices.Sort(wanted)
	slices.Sort(have)
	if slices.Equal(wanted, have) {
		return nil
	}
	p := url.Values{"InstanceId": {i.ID}}
	aws.List(p, "GroupId", wanted...)
	return r.Do(ctx, "ModifyInstanceAttribute", p, nil)
}

var deleteFirewall = flow("do", map[string]action[contract.RefParams, none]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		g, r, err := where(ctx, a, op.Params.Ref, group)
		if err != nil {
			return steps.Next{}, err
		}
		if r.Name == "" {
			return steps.Finish(nil), nil
		}
		full, err := fullFirewall(ctx, r, g)
		if err != nil {
			return steps.Next{}, err
		}
		if len(full.Servers) > 0 {
			return steps.Next{}, protocol.Errorf(protocol.Conflict, "The firewall %s still protects %s.", g.Name, count(len(full.Servers)))
		}
		err = busy(r.Do(ctx, "DeleteSecurityGroup", url.Values{"GroupId": {g.ID}}, nil))
		return waiting("Deleting the firewall", "The firewall was not deleted in time. Something may still use it."), err
	},
})

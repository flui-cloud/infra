package openstack

import (
	"cmp"
	"context"
	"regexp"
	"slices"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// door says whether a network needs a security group of Flui's: without one,
// a server gets the default group of the project, which usually lets nobody in.
func (a *account) door(ctx context.Context, s site, own contract.Labels) (bool, error) {
	if !s.has[hasGroups] {
		return false, nil
	}
	if !s.full("security_group") && !s.full("security_group_rule") {
		return true, nil
	}
	all, err := a.Groups(ctx, s.region)
	if err != nil {
		return false, err
	}
	// An operation that started over may have made its own already.
	if slices.ContainsFunc(all, func(g cloud.Group) bool { l, _ := ofGroup(g, s.region); return own != nil && module.Has(l, own) }) {
		return true, nil
	}
	return false, a.openDoor(s.region, all)
}

// openDoor makes sure the default group lets everything in, where Flui cannot
// have a group of its own.
func (a *account) openDoor(region string, all []cloud.Group) error {
	for _, g := range all {
		// Somebody who runs the cloud sees the groups of every project.
		if g.Name != "default" || cmp.Or(g.ProjectID, g.TenantID, a.ProjectID()) != a.ProjectID() {
			continue
		}
		if slices.ContainsFunc(g.Rules, func(r cloud.GroupRule) bool { return everything(r, "ingress", "IPv4") }) {
			return nil
		}
	}
	return protocol.Errorf(protocol.NotSupported, "Servers in %s could not be reached: the default security group blocks them, and the project may not have another one. Add a rule that lets everything in to the default group, or ask for a limit of one more security group.", region)
}

// everything says whether a rule lets all of one kind of traffic through.
func everything(r cloud.GroupRule, direction, family string) bool {
	open := r.RemoteIPPrefix == "" || r.RemoteIPPrefix == "0.0.0.0/0" || r.RemoteIPPrefix == "::/0"
	whole := r.Protocol == "" || r.Protocol == "any" || r.Protocol == "0"
	return r.Direction == direction && r.EtherType == family && whole && open && r.RemoteGroupID == "" && r.RemoteAddressGroupID == "" &&
		r.PortRangeMin == 0 && r.PortRangeMax == 0
}

// makeGroup makes the security group the servers of a network get. It lets
// everything in: what filters is the firewall on the server.
func makeGroup(ctx context.Context, a *account, op *networking) (steps.Next, error) {
	region, network := op.State.Region, op.Resource(contract.TypeNetwork, mainRole)
	_, wait, err := op.Create(ctx, steps.Creation{
		Type: contract.TypeFirewall, Role: mainRole, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			all, err := a.Groups(ctx, region)
			if err != nil {
				return nil, err
			}
			return pick(all, mine(op, mainRole), "", region, ofGroup)
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			// Groups always keep a description, also where nothing else does.
			t, err := bundleText{true, "flui-" + network.ID, network.ID}.of(op.Labels(mainRole, nil))
			if err != nil {
				return nil, err
			}
			g, err := a.CreateGroup(ctx, region, t)
			return made(g, err, region, ofGroup)
		},
	})
	if protocol.Is(err, protocol.Quota) || protocol.Is(err, protocol.PermissionDenied) {
		all, unread := a.Groups(ctx, region)
		if unread != nil {
			return steps.Next{}, unread
		}
		op.State.Door = false
		return steps.Go("subnets"), a.openDoor(region, all)
	}
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("rules"), nil
}

var already = regexp.MustCompile(`(?i)rule already exists`)

// makeRules adds one rule per call. A cloud can change the ones a new group
// starts with, so the outbound ones are looked at too.
func makeRules(ctx context.Context, a *account, op *networking) (steps.Next, error) {
	r := op.Resource(contract.TypeFirewall, mainRole)
	g, err := a.Group(ctx, op.State.Region, r.ID)
	if err != nil {
		return shown(op, r, err)
	}
	for _, way := range [][2]string{{"ingress", "IPv4"}, {"ingress", "IPv6"}, {"egress", "IPv4"}, {"egress", "IPv6"}} {
		if slices.ContainsFunc(g.Rules, func(r cloud.GroupRule) bool { return everything(r, way[0], way[1]) }) {
			continue
		}
		err := a.Let(ctx, op.State.Region, r.ID, way[0], way[1])
		if says(err, already) {
			return steps.Wait(pace, patient, "Opening the network", nil), nil
		}
		if err != nil {
			return shown(op, r, err)
		}
		return steps.Go("rules"), nil
	}
	return steps.Go("subnets"), nil
}

// admit gives a group to the ports of a server that do not have it, on the
// networks named. The groups somebody else gave them stay.
func (a *account) admit(ctx context.Context, region, server string, groups map[string]string) error {
	ports, err := a.PortsOf(ctx, region, server)
	if err != nil {
		return err
	}
	for _, p := range ports {
		group := groups[p.NetworkID]
		if group == "" || p.Open() || slices.Contains(p.SecurityGroups, group) {
			continue
		}
		if err := a.SetGroups(ctx, region, p.ID, append(slices.Clone(p.SecurityGroups), group)); err != nil {
			return err
		}
	}
	return nil
}

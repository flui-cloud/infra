package openstack

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// behind are the subnets a router has a port in.
func behind(router string, ports []cloud.GuardedPort) []string {
	out := []string{}
	for _, p := range ports {
		// The owner of these ports has another name on a router in more than one
		// place, and its way out to the public network is not one of them.
		if p.DeviceID != router || strings.Contains(p.DeviceOwner, "gateway") || strings.Contains(p.DeviceOwner, "snat") {
			continue
		}
		for _, at := range p.FixedIPs {
			if at.SubnetID != "" && !slices.Contains(out, at.SubnetID) {
				out = append(out, at.SubnetID)
			}
		}
	}
	return out
}

// dropRouter deletes a router with what is linked to it, where the cloud keeps
// no text.
func (a *account) dropRouter(ctx context.Context, region, router string) error {
	ports, err := a.PortsOf(ctx, region, router)
	if err != nil {
		return err
	}
	for _, subnet := range behind(router, ports) {
		if err := a.part(ctx, region, router, subnet); err != nil {
			return err
		}
	}
	return a.DeleteRouter(ctx, region, router)
}

// part explains the one refusal that time does not solve: an address somebody
// else uses through this router.
func (a *account) part(ctx context.Context, region, router, subnet string) error {
	err := module.Gone(a.Part(ctx, region, router, subnet))
	if !protocol.Is(err, protocol.Conflict) {
		return err
	}
	all, unread := a.Addresses(ctx, region)
	if unread != nil {
		return unread
	}
	used := []string{}
	for _, one := range all {
		if one.RouterID == router {
			used = append(used, one.FloatingIP)
		}
	}
	if len(used) == 0 {
		return err
	}
	return protocol.Errorf(protocol.Conflict, "The network still carries a public address that Flui did not delete: %s. Delete it in the cloud, or take it off what uses it, and try again.", strings.Join(used, ", "))
}

// deleteNetwork takes what Flui made around the network with it, one thing per
// call and in the order the cloud accepts.
var deleteNetwork = flow("do", map[string]action[contract.RefParams, none]{
	"do": func(ctx context.Context, a *account, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		b, err := a.whereIs(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if b.empty() {
			return steps.Finish(nil), nil
		}
		return steps.Wait(pace, patient, "Deleting the network", tooSlow("The network was not deleted in time.")), a.takeDown(ctx, b)
	},
})

func (a *account) takeDown(ctx context.Context, b bundle) error {
	switch {
	case len(serversIn(b.id, b.ports)) > 0:
		return protocol.Errorf(protocol.Conflict, "A server is still connected to the network.").After(2 * pace)
	case len(b.routers) > 0:
		return module.Gone(a.dropRouter(ctx, b.region, b.routers[0].ID))
	case len(b.subnets) > 0:
		return module.Gone(a.DeleteSubnet(ctx, b.region, b.subnets[0].ID))
	case len(b.groups) > 0:
		return module.Gone(a.DeleteGroup(ctx, b.region, b.groups[0].ID))
	}
	return module.Gone(a.DeleteNetwork(ctx, b.region, b.id))
}

type joinState struct {
	Region string `json:"region,omitempty"`
	After  int64  `json:"after,omitempty"`
}

// describes asks whether the cloud keeps a description on everything.
func (a *account) describes(ctx context.Context, region string) (bool, error) {
	has, err := a.Extensions(ctx, region)
	return has[hasDescriptions], err
}

var addSubnet = flow("do", map[string]action[contract.ChangeSubnetParams, none]{
	"do": func(ctx context.Context, a *account, op *steps.Op[contract.ChangeSubnetParams, none]) (steps.Next, error) {
		cut := op.Params.Subnet.Range
		if err := cidr(cut); err != nil {
			return steps.Next{}, err
		}
		b, err := a.theNetwork(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		describes, err := a.describes(ctx, b.region)
		if err != nil {
			return steps.Next{}, err
		}
		wait, err := makeSubnet(ctx, a, op, bundleText{describes, b.toNetwork().Name, b.id}, b.region, cut, len(b.routers) > 0)
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("link"), nil
	},
	"link": func(ctx context.Context, a *account, op *steps.Op[contract.ChangeSubnetParams, none]) (steps.Next, error) {
		b, err := a.theNetwork(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		made := op.Resource(contract.TypeSubnet, subnetRole(op.Params.Subnet.Range))
		if !slices.ContainsFunc(b.subnets, func(n cloud.SubnetInfo) bool { return n.ID == made.ID }) {
			return steps.Wait(pace, patient, "Waiting for the new range", tooSlow("The new range was not ready in time.")), nil
		}
		if len(b.routers) > 0 {
			if err := a.join(ctx, b.region, b.routers[0].ID, made.ID); err != nil {
				return steps.Next{}, err
			}
		}
		return steps.Finish(b.toNetwork()), nil
	},
})

var deleteSubnet = flow("do", map[string]action[contract.ChangeSubnetParams, none]{
	"do": func(ctx context.Context, a *account, op *steps.Op[contract.ChangeSubnetParams, none]) (steps.Next, error) {
		b, err := a.theNetwork(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		for _, one := range b.subnets {
			if one.CIDR != op.Params.Subnet.Range {
				continue
			}
			// Without its way out the subnet would still hold the servers in it.
			if inUse(one.ID, b.ports) {
				return steps.Next{}, protocol.Errorf(protocol.Conflict, "A server still has an address in this range.")
			}
			for _, r := range b.routers {
				if !slices.Contains(behind(r.ID, b.ports), one.ID) {
					continue
				}
				if err := a.part(ctx, b.region, r.ID, one.ID); err != nil {
					return steps.Next{}, err
				}
			}
			return steps.Wait(pace, patient, "Deleting the range", tooSlow("The range was not deleted in time.")), module.Gone(a.DeleteSubnet(ctx, b.region, one.ID))
		}
		return steps.Finish(b.toNetwork()), nil
	},
})

func inUse(subnet string, ports []cloud.GuardedPort) bool {
	return slices.ContainsFunc(ports, func(p cloud.GuardedPort) bool {
		return strings.HasPrefix(p.DeviceOwner, "compute:") && slices.ContainsFunc(p.FixedIPs, func(at cloud.FixedIP) bool { return at.SubnetID == subnet })
	})
}

type joining = steps.Op[contract.ServerNetworkParams, joinState]

// link connects a running server to a network, or takes it off.
func link(connect bool) protocol.Handler {
	return flow("do", map[string]action[contract.ServerNetworkParams, joinState]{
		"do": func(ctx context.Context, a *account, op *joining) (steps.Next, error) {
			return changeCard(ctx, a, op, connect)
		},
		"door": openCard,
		"read": func(ctx context.Context, a *account, op *joining) (steps.Next, error) {
			return readCard(ctx, a, op, connect)
		},
	})
}

func changeCard(ctx context.Context, a *account, op *joining, connect bool) (steps.Next, error) {
	b, err := a.theNetwork(ctx, op.Params.Ref)
	if err != nil {
		return steps.Next{}, err
	}
	op.State.Region = b.region
	_, server := module.Split(op.Params.Server)
	ports, err := a.PortsOf(ctx, b.region, server)
	if err != nil {
		return steps.Next{}, err
	}
	ports = slices.DeleteFunc(ports, func(p cloud.GuardedPort) bool { return p.NetworkID != b.id })
	if !connect {
		return steps.Go("read"), a.leave(ctx, b.region, server, ports)
	}
	if len(ports) > 0 {
		return steps.Go("door"), nil
	}
	if op.Attempt > 1 {
		op.State.After = time.Now().Add(settle).UnixMilli()
	}
	if now() < op.State.After {
		return steps.Wait(min(pace, settle/4), 0, "Checking what the last attempt left", nil), nil
	}
	if err := a.AttachInterface(ctx, b.region, server, b.id); err != nil {
		return steps.Next{}, err
	}
	return steps.Go("door"), nil
}

func openCard(ctx context.Context, a *account, op *joining) (steps.Next, error) {
	b, err := a.theNetwork(ctx, op.Params.Ref)
	if err != nil {
		return steps.Next{}, err
	}
	_, server := module.Split(op.Params.Server)
	if !slices.Contains(serversIn(b.id, b.ports), server) {
		return steps.Wait(pace, patient, "Waiting for the private network", tooSlow("The private network did not change in time.")), nil
	}
	if len(b.groups) > 0 {
		if err := a.admit(ctx, b.region, server, map[string]string{b.id: b.groups[0].ID}); err != nil {
			return steps.Next{}, err
		}
	}
	return steps.Go("read"), nil
}

func readCard(ctx context.Context, a *account, op *joining, connect bool) (steps.Next, error) {
	_, server := module.Split(op.Params.Server)
	_, network := module.Split(op.Params.Ref)
	o, region, err := a.whereIsServer(ctx, contract.Ref{ID: server, Location: op.State.Region})
	if err != nil {
		return steps.Next{}, err
	}
	if region == "" {
		return steps.Next{}, missing("server")
	}
	out, err := a.describe(ctx, region, o)
	if err != nil {
		return steps.Next{}, err
	}
	if slices.ContainsFunc(out.Addresses.Private, func(at contract.PrivateAddress) bool { return at.Network == network }) != connect {
		return steps.Wait(pace, patient, "Waiting for the private network", tooSlow("The private network did not change in time.")), nil
	}
	return steps.Finish(out), nil
}

// leave refuses to take a server off the network its public address comes
// through: nobody could reach it any more.
func (a *account) leave(ctx context.Context, region, server string, ports []cloud.GuardedPort) error {
	all, err := orNone(a.Addresses)(ctx, region)
	if err != nil {
		return err
	}
	for _, p := range ports {
		if slices.ContainsFunc(all, func(one cloud.Address) bool { return one.PortID == p.ID }) {
			return protocol.Errorf(protocol.InvalidRequest, "The public address of this server comes through this network. Without it the server could not be reached.")
		}
	}
	for _, p := range ports {
		if err := module.Gone(a.DetachInterface(ctx, region, server, p.ID)); err != nil {
			return err
		}
	}
	return nil
}

func private(ip string) bool {
	at, err := netip.ParseAddr(ip)
	return err == nil && inside(at)
}

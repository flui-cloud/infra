package google

import (
	"context"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	addressRole = "public"
	// serverLabel is, on a fixed address, the server that has it: by it the
	// address goes with its server even when that is long gone. A label,
	// because a description cannot change.
	serverLabel = "flui-server"
	// outside is the name of a server's way to a public address.
	outside = "External NAT"
)

// serversAt are the servers by the link other things know them by.
func serversAt(all []*compute.Instance) map[string]string {
	out := map[string]string{}
	for _, s := range all {
		out[path(s.SelfLink)] = digits(s.Id)
	}
	return out
}

func holder(users []string, servers map[string]string) string {
	for _, u := range users {
		if id := servers[path(u)]; id != "" {
			return id
		}
	}
	return ""
}

func toAddress(at *compute.Address, servers map[string]string) contract.FixedPublicAddress {
	t := ofAddress(at)
	return contract.FixedPublicAddress{Ref: t.ref(), IP: at.Address, Server: holder(at.Users, servers), Labels: t.shown()}
}

func listAddresses(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.AddressesResult, error) {
	out := contract.AddressesResult{Addresses: []contract.FixedPublicAddress{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	var all []*compute.Address
	var servers []*compute.Instance
	err = module.Together(ctx, module.Into(&all, a.addresses), module.Into(&servers, a.servers))
	for _, at := range all {
		if err == nil && ofAddress(at).carries(p.Labels) {
			out.Addresses = append(out.Addresses, toAddress(at, serversAt(servers)))
		}
	}
	return out, err
}

// owned writes on an address whose it is.
func (a account) owned(ctx context.Context, s *state, at *compute.Address, server string) error {
	labels := map[string]string{}
	for k, v := range at.Labels {
		labels[k] = v
	}
	labels[serverLabel] = server
	return s.begun(a.Addresses.SetLabels(a.project, last(at.Region), digits(at.Id),
		&compute.RegionSetLabelsRequest{Labels: labels, LabelFingerprint: at.LabelFingerprint}).Context(ctx).Do())
}

// way is how a server reaches the internet, or nothing.
func way(i *compute.Instance) *compute.AccessConfig {
	if len(i.NetworkInterfaces) == 0 || len(i.NetworkInterfaces[0].AccessConfigs) == 0 {
		return nil
	}
	return i.NetworkInterfaces[0].AccessConfigs[0]
}

func (a account) unreachable(ctx context.Context, s *state, i *compute.Instance) error {
	return s.begun(a.Instances.DeleteAccessConfig(a.project, last(i.Zone), digits(i.Id), way(i).Name, i.NetworkInterfaces[0].Name).Context(ctx).Do())
}

// reachable gives a server an address: the fixed one, or an ordinary one when
// there is none.
func (a account) reachable(ctx context.Context, s *state, i *compute.Instance, ip string) error {
	if len(i.NetworkInterfaces) == 0 {
		return protocol.Errorf(protocol.InvalidRequest, "The server %s is in no network.", ofServer(i).title)
	}
	return s.begun(a.Instances.AddAccessConfig(a.project, last(i.Zone), digits(i.Id), i.NetworkInterfaces[0].Name,
		&compute.AccessConfig{Type: "ONE_TO_ONE_NAT", Name: outside, NatIP: ip}).Context(ctx).Do())
}

const moving = "Moving the address"

// moveAddress lets another server answer on an address the world already
// knows. The server that had it may be gone. When it is not, it gets an
// ordinary address, without which it could not reach the internet.
var moveAddress = one(func(ctx context.Context, a account, op *steps.Op[contract.MoveAddressParams, state]) (steps.Next, error) {
	at, err := byID(ctx, op.Params.Ref, "fixed address", a.addresses, ofAddress)
	if err != nil {
		return steps.Next{}, err
	}
	t := ofAddress(at)
	if t.labels[contract.LabelInstallation] != op.Installation {
		return steps.Next{}, foreign(t.id)
	}
	to, err := byID(ctx, op.Params.Server, "server", a.servers, ofServer)
	if err != nil {
		return steps.Next{}, err
	}
	if in := ofServer(to).region; in != t.region {
		return steps.Next{}, protocol.Invalid("server", "The address is in %s and the server in %s. An address stays in its region.", t.region, in)
	}
	servers, err := a.servers(ctx)
	if err != nil {
		return steps.Next{}, err
	}
	id := digits(to.Id)
	had := holder(at.Users, serversAt(servers))
	switch {
	case at.Labels[serverLabel] != id:
		if had != id {
			op.State.From = had
		}
		return working(op, moving), a.owned(ctx, &op.State, at, id)
	case had != "" && had != id:
		op.State.From = had
		for _, i := range servers {
			if digits(i.Id) != had {
				continue
			}
			if way(i) == nil || way(i).NatIP != at.Address {
				return waiting(moving), nil
			}
			return working(op, moving), a.unreachable(ctx, &op.State, i)
		}
	case way(to) != nil && way(to).NatIP != at.Address:
		return working(op, moving), a.unreachable(ctx, &op.State, to)
	case way(to) == nil:
		return working(op, moving), a.reachable(ctx, &op.State, to, at.Address)
	}
	for _, i := range servers {
		if digits(i.Id) == op.State.From && way(i) == nil {
			return working(op, moving), a.reachable(ctx, &op.State, i, "")
		}
	}
	return steps.Finish(toAddress(at, serversAt(servers))), nil
})

func foreign(id string) error {
	return protocol.Errorf(protocol.InvalidRequest, "%s does not belong to this installation of Flui.", id)
}

func (a account) dropAddress(ctx context.Context, s *state, at *compute.Address) error {
	return going(s, func() (*compute.Operation, error) {
		return a.Addresses.Delete(a.project, last(at.Region), digits(at.Id)).Context(ctx).Do()
	})
}

// leaving are the fixed addresses that go with a server.
func (a account) leaving(ctx context.Context, server contract.Ref) ([]*compute.Address, error) {
	_, id := module.Split(server)
	if !anID.MatchString(id) {
		return nil, nil
	}
	var all []*compute.Address
	var servers []*compute.Instance
	err := module.Together(ctx, module.Into(&all, a.addresses), module.Into(&servers, a.servers))
	out := []*compute.Address{}
	for _, at := range all {
		// A move cut short leaves it on another server, which goes on answering
		// there.
		if on := holder(at.Users, serversAt(servers)); on != "" && on != id {
			continue
		}
		if at.Labels[serverLabel] == id && ofAddress(at).labels[contract.LabelManagedBy] == contract.ManagedByFlui {
			out = append(out, at)
		}
	}
	return out, err
}

package oracle

import (
	"context"
	"maps"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	addressRole = "public"
	moving      = "Moving the address"
)

// holder is the server an address is on, or nothing.
func (r region) holder(ctx context.Context, at core.PublicIp) (string, error) {
	if value(at.PrivateIpId) == "" {
		return "", nil
	}
	inner, err := r.network.GetPrivateIp(ctx, core.GetPrivateIpRequest{PrivateIpId: at.PrivateIpId})
	if err = said(err); protocol.Is(err, protocol.NotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	plugs, err := r.allPlugs(ctx)
	for _, p := range plugs {
		if value(p.VnicId) == value(inner.VnicId) {
			return value(p.InstanceId), err
		}
	}
	return "", err
}

func (r region) toAddress(at core.PublicIp, server string) contract.FixedPublicAddress {
	t := r.ofAddress(at)
	return contract.FixedPublicAddress{Ref: t.ref(), IP: value(at.IpAddress), Server: server, Labels: t.labels}
}

func listAddresses(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.AddressesResult, error) {
	out := contract.AddressesResult{Addresses: []contract.FixedPublicAddress{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := everywhere(ctx, a, func(ctx context.Context, r region) ([]contract.FixedPublicAddress, error) {
		all, err := r.addresses(ctx)
		here := []contract.FixedPublicAddress{}
		for _, at := range all {
			if !r.ofAddress(at).carries(p.Labels) {
				continue
			}
			server, err := r.holder(ctx, at)
			if err != nil {
				return nil, err
			}
			here = append(here, r.toAddress(at, server))
		}
		return here, err
	})
	out.Addresses = append(out.Addresses, found...)
	return out, err
}

// facing is the public address on a private one, fixed or not.
func (r region) facing(ctx context.Context, inner *core.PrivateIp) (*core.PublicIp, error) {
	out, err := r.network.GetPublicIpByPrivateIpId(ctx, core.GetPublicIpByPrivateIpIdRequest{GetPublicIpByPrivateIpIdDetails: core.GetPublicIpByPrivateIpIdDetails{PrivateIpId: inner.Id}})
	if err = said(err); protocol.Is(err, protocol.NotFound) {
		return nil, nil
	}
	return &out.PublicIp, err
}

// put moves a fixed address, or takes it off when there is nowhere to put it.
func (r region) put(ctx context.Context, address, on *string) error {
	_, err := r.network.UpdatePublicIp(ctx, core.UpdatePublicIpRequest{PublicIpId: address, UpdatePublicIpDetails: core.UpdatePublicIpDetails{PrivateIpId: on}})
	return said(err)
}

func (r region) dropAddress(ctx context.Context, id string) error {
	_, err := r.network.DeletePublicIp(ctx, core.DeletePublicIpRequest{PublicIpId: &id})
	return going(err)
}

// between says that an address is on its way somewhere.
func between(at core.PublicIp) bool {
	switch at.LifecycleState {
	case core.PublicIpLifecycleStateProvisioning, core.PublicIpLifecycleStateAssigning, core.PublicIpLifecycleStateUnassigning, core.PublicIpLifecycleStateTerminating:
		return true
	}
	return false
}

type relocation = steps.Op[contract.MoveAddressParams, state]

// moveAddress lets another server answer on an address the world already
// knows. The server that had it may be gone. When it is not, it gets an
// ordinary address, without which it could not reach the internet.
var moveAddress = creating("take", map[string]action[contract.MoveAddressParams]{
	"take": func(ctx context.Context, a account, op *relocation) (steps.Next, error) {
		at, r, to, err := a.route(ctx, op)
		if err != nil {
			return steps.Next{}, err
		}
		inner, err := r.inner(ctx, to)
		if err != nil {
			return steps.Next{}, err
		}
		if inner == nil || between(at) {
			return waiting(moving), nil
		}
		id := value(to.Id)
		had, err := r.holder(ctx, at)
		if err != nil {
			return steps.Next{}, err
		}
		if had != "" && had != id {
			op.State.From = had
		}
		if at.FreeformTags[serverTag] != id {
			return waiting(moving), r.owned(ctx, at, id)
		}
		if had == id {
			return steps.Go("replace"), nil
		}
		has, err := r.facing(ctx, inner)
		if err != nil {
			return steps.Next{}, err
		}
		switch {
		case has == nil:
			err = r.put(ctx, at.Id, inner.Id)
		case between(*has):
		case has.Lifetime == core.PublicIpLifetimeReserved:
			err = r.put(ctx, has.Id, new(""))
		default:
			err = r.dropAddress(ctx, value(has.Id))
		}
		return waiting(moving), err
	},
	"replace": func(ctx context.Context, a account, op *relocation) (steps.Next, error) {
		at, r, to, err := a.route(ctx, op)
		if err != nil {
			return steps.Next{}, err
		}
		done, err := a.replaced(ctx, r, op)
		if err != nil || !done {
			return waiting(moving), err
		}
		return steps.Finish(r.toAddress(at, value(to.Id))), nil
	},
})

// route reads the address and where it goes.
func (a account) route(ctx context.Context, op *relocation) (core.PublicIp, region, core.Instance, error) {
	at, r, err := a.address(ctx, op.Params.Ref)
	if err != nil {
		return at, r, core.Instance{}, err
	}
	if t := r.ofAddress(at); t.labels[contract.LabelInstallation] != op.Installation {
		return at, r, core.Instance{}, foreign(t.id)
	}
	to, there, err := a.server(ctx, op.Params.Server)
	if err == nil && there.name != r.name {
		err = protocol.Invalid("server", "The address is in %s and the server in %s. An address stays in its region.", r.name, there.name)
	}
	return at, r, to, err
}

// replaced gives an ordinary address to the server that lost the fixed one.
func (a account) replaced(ctx context.Context, r region, op *relocation) (bool, error) {
	if op.State.From == "" {
		return true, nil
	}
	lost, _, err := a.server(ctx, contract.Ref{ID: op.State.From, Location: r.name})
	if protocol.Is(err, protocol.NotFound) || err == nil && lost.LifecycleState == core.InstanceLifecycleStateTerminating {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	inner, err := r.inner(ctx, lost)
	if inner == nil || err != nil {
		return err == nil, err
	}
	has, err := r.facing(ctx, inner)
	if has != nil || err != nil {
		return has != nil && !between(*has), err
	}
	_, err = r.network.CreatePublicIp(ctx, core.CreatePublicIpRequest{OpcRetryToken: token(op, "ordinary"), CreatePublicIpDetails: core.CreatePublicIpDetails{
		CompartmentId: inner.CompartmentId, Lifetime: core.CreatePublicIpDetailsLifetimeEphemeral, PrivateIpId: inner.Id}})
	return false, said(err)
}

// owned writes on an address whose it is: by it the address goes with its
// server even when that is long gone.
func (r region) owned(ctx context.Context, at core.PublicIp, server string) error {
	tags := maps.Clone(at.FreeformTags)
	if tags == nil {
		tags = map[string]string{}
	}
	tags[serverTag] = server
	_, err := r.network.UpdatePublicIp(ctx, core.UpdatePublicIpRequest{PublicIpId: at.Id, UpdatePublicIpDetails: core.UpdatePublicIpDetails{FreeformTags: tags}})
	return said(err)
}

func foreign(id string) error {
	return protocol.Errorf(protocol.InvalidRequest, "%s does not belong to this installation of Flui.", id)
}

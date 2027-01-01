package openstack

import (
	"context"
	"slices"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// order is the one in which things can go. An address and a volume are in use
// until their server is gone, a subnet until its router is, and a group until
// nothing has a port with it.
var order = []contract.ResourceType{contract.TypeServer, contract.TypeAddress, contract.TypeVolume, contract.TypeGateway,
	contract.TypeSubnet, contract.TypeFirewall, contract.TypeNetwork}

// resources is every kind of thing Flui makes here, and how to list it.
func (a *account) resources(ctx context.Context, region string, want contract.Labels) ([]contract.Resource, error) {
	found := make([][]contract.Resource, 7)
	err := module.Together(ctx,
		looking(&found[0], region, want, a.Servers, ofServer),
		looking(&found[1], region, want, orNone(a.Addresses), ofAddress),
		looking(&found[2], region, want, a.volumesIn, ofVolume),
		looking(&found[3], region, want, orNone(a.Routers), ofRouter),
		looking(&found[4], region, want, a.Subnets, ofSubnet),
		looking(&found[5], region, want, orNone(a.Groups), ofGroup),
		looking(&found[6], region, want, a.Networks, ofNetwork))
	if err != nil {
		return nil, err
	}
	loose, err := a.strays(ctx, region)
	for _, one := range loose {
		if module.Has(one.server.Metadata, want) {
			_, r := ofAddress(one.address, region)
			r.Key, r.Role = one.server.Metadata[contract.LabelKey], mainRole
			found[1] = append(found[1], *r)
		}
	}
	return slices.Concat(found...), err
}

// volumesIn is empty in a region without block storage.
func (a *account) volumesIn(ctx context.Context, region string) ([]cloud.Volume, error) {
	if !a.disks(region) {
		return nil, nil
	}
	return a.Volumes(ctx, region)
}

func looking[T any](to *[]contract.Resource, region string, want contract.Labels, list func(ctx context.Context, region string) ([]T, error), read kept[T]) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		all, err := list(ctx, region)
		for _, one := range all {
			if has, r := read(one, region); module.Has(has, want) {
				*to = append(*to, *r)
			}
		}
		return err
	}
}

func findResources(ctx context.Context, c *protocol.Connection, p contract.FindParams) (contract.FindResult, error) {
	out := contract.FindResult{Resources: []contract.Resource{}}
	if p.Installation == "" {
		return out, protocol.Invalid("installation", "Say which installation of Flui to look for.")
	}
	a, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	want := contract.Labels{contract.LabelInstallation: p.Installation}
	if p.Key != "" {
		want[contract.LabelKey] = p.Key
	}
	found, err := module.Everywhere(ctx, a.usable(), func(ctx context.Context, region string) ([]contract.Resource, error) {
		return a.resources(ctx, region, want)
	})
	if err != nil {
		return out, err
	}
	out.Resources = append(out.Resources, slices.Concat(found...)...)
	return out, nil
}

// deleteState remembers what was already asked to go: from then on, not
// finding it means it is gone, however recent it is.
type deleteState struct {
	Asked map[string]bool `json:"asked,omitempty"`
}

type deletion = steps.Op[contract.DeleteResourcesParams, deleteState]

var deleteResources = flow("read", map[string]action[contract.DeleteResourcesParams, deleteState]{
	"read": func(_ context.Context, _ *account, op *deletion) (steps.Next, error) {
		for _, r := range op.Params.Resources {
			if !slices.Contains(order, r.Type) {
				return steps.Next{}, protocol.Invalid("resources", "This module does not know how to delete a %s.", r.Type)
			}
		}
		op.Resources = op.Params.Resources
		return steps.Go("do"), nil
	},
	"do": func(ctx context.Context, a *account, op *deletion) (steps.Next, error) {
		return steps.Drain(op, "do", order, func(r *contract.Resource) (steps.Next, error) { return a.remove(ctx, op, r) })
	},
})

// thing is a resource as the cloud has it now.
type thing struct {
	there  bool
	labels contract.Labels
	// ask deletes it, and is missing where that makes no sense now.
	ask func(ctx context.Context) error
}

// remove deletes one thing and goes on once the cloud no longer shows it.
func (a *account) remove(ctx context.Context, op *deletion, r *contract.Resource) (steps.Next, error) {
	found, err := a.look(ctx, *r)
	if err != nil {
		return steps.Next{}, err
	}
	switch {
	case !found.there && op.Young(r, settle) && !op.State.Asked[r.ID]:
		return steps.Wait(pace, patient, "Waiting for the provider to show what to delete", nil), nil
	case !found.there:
		op.Forget(r.Type, r.ID)
		return steps.Go("do"), nil
	case !module.Has(found.labels, contract.Labels{contract.LabelInstallation: op.Installation}):
		return steps.Next{}, protocol.Errorf(protocol.InvalidRequest, "%s does not belong to this installation of Flui.", r.ID)
	}
	if found.ask != nil {
		if err := module.Gone(found.ask(ctx)); err != nil {
			return steps.Next{}, err
		}
		if op.State.Asked == nil {
			op.State.Asked = map[string]bool{}
		}
		op.State.Asked[r.ID] = true
	}
	return steps.Wait(pace, patient, "Deleting what was made", protocol.Errorf(protocol.Conflict, "The cloud did not delete everything in time.")), nil
}

func (a *account) look(ctx context.Context, r contract.Resource) (thing, error) {
	region, id := module.Split(r.Ref)
	switch r.Type {
	case contract.TypeServer:
		return a.lookForServer(ctx, r.Ref)
	case contract.TypeVolume:
		return a.lookForVolume(ctx, r.Ref)
	}
	found, err := module.Everywhere(ctx, module.Search(a.Regions(cloud.Network), region), func(ctx context.Context, region string) (thing, error) {
		return a.lookInNetwork(ctx, r.Type, region, id)
	})
	for _, one := range found {
		if one.there {
			return one, err
		}
	}
	return thing{}, err
}

func (a *account) lookForServer(ctx context.Context, ref contract.Ref) (thing, error) {
	o, region, err := a.whereIsServer(ctx, ref)
	if err != nil || region == "" {
		return thing{}, err
	}
	out := thing{there: true, labels: o.Metadata}
	if !leaving(o) {
		out.ask = func(ctx context.Context) error { return a.dropServer(ctx, region, o) }
	}
	return out, nil
}

func (a *account) lookForVolume(ctx context.Context, ref contract.Ref) (thing, error) {
	v, region, err := a.whereIsVolume(ctx, ref)
	if err != nil || region == "" {
		return thing{}, err
	}
	return thing{true, v.Metadata, func(ctx context.Context) error {
		if free, err := a.release(ctx, region, v); err != nil || !free {
			return err
		}
		return a.DeleteVolume(ctx, region, v.ID)
	}}, nil
}

// lookInNetwork finds a thing of the network service by its id.
func (a *account) lookInNetwork(ctx context.Context, t contract.ResourceType, region, id string) (thing, error) {
	switch t {
	case contract.TypeAddress:
		return among(ctx, region, id, orNone(a.Addresses), ofAddress, a.DeleteAddress)
	case contract.TypeGateway:
		return among(ctx, region, id, orNone(a.Routers), ofRouter, a.dropRouter)
	case contract.TypeSubnet:
		return among(ctx, region, id, a.Subnets, ofSubnet, a.DeleteSubnet)
	case contract.TypeFirewall:
		return among(ctx, region, id, orNone(a.Groups), ofGroup, a.DeleteGroup)
	}
	return among(ctx, region, id, a.Networks, ofNetwork, a.DeleteNetwork)
}

func among[T any](ctx context.Context, region, id string, list func(ctx context.Context, region string) ([]T, error), read kept[T], ask func(ctx context.Context, region, id string) error) (thing, error) {
	all, err := list(ctx, region)
	for _, one := range all {
		if has, r := read(one, region); r.ID == id {
			return thing{true, has, func(ctx context.Context) error { return ask(ctx, region, id) }}, err
		}
	}
	return thing{}, err
}

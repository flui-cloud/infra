package ovh

import (
	"cmp"
	"context"
	"slices"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// order is the one in which things can go. A volume is in use until its server
// is gone, and so is a network.
var order = []contract.ResourceType{contract.TypeServer, contract.TypeVolume, contract.TypeSubnet, contract.TypeNetwork}

func findResources(ctx context.Context, c *protocol.Connection, p contract.FindParams) (contract.FindResult, error) {
	out := contract.FindResult{Resources: []contract.Resource{}}
	if p.Installation == "" {
		return out, protocol.Invalid("installation", "Say which installation of Flui to look for.")
	}
	s, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	want := contract.Labels{contract.LabelInstallation: p.Installation}
	if p.Key != "" {
		want[contract.LabelKey] = p.Key
	}
	looks := []struct {
		service string
		look    func(ctx context.Context, region string) ([]contract.Resource, error)
	}{
		{openstack.Compute, func(ctx context.Context, region string) ([]contract.Resource, error) {
			all, err := s.Servers(ctx, region)
			return labelled(all, want, func(o openstack.Server) (contract.Labels, *contract.Resource) {
				return o.Metadata, serverResource(o, region)
			}), err
		}},
		{openstack.BlockStorage, func(ctx context.Context, region string) ([]contract.Resource, error) {
			all, err := s.Volumes(ctx, region)
			return labelled(all, want, func(v openstack.Volume) (contract.Labels, *contract.Resource) {
				return v.Metadata, volumeResource(v, region)
			}), err
		}},
		{openstack.Network, func(ctx context.Context, region string) ([]contract.Resource, error) {
			return networksOf(ctx, s, region, p)
		}},
	}
	for _, l := range looks {
		found, err := module.Everywhere(ctx, s.Regions(l.service), l.look)
		if err != nil {
			return out, err
		}
		out.Resources = append(out.Resources, slices.Concat(found...)...)
	}
	return out, nil
}

func labelled[T any](all []T, want contract.Labels, read func(T) (contract.Labels, *contract.Resource)) []contract.Resource {
	found := []contract.Resource{}
	for _, one := range all {
		if has, r := read(one); module.Has(has, want) {
			found = append(found, *r)
		}
	}
	return found
}

// networksOf finds networks and their subnets by name: neither keeps labels.
func networksOf(ctx context.Context, s *openstack.Session, region string, p contract.FindParams) ([]contract.Resource, error) {
	networks, err := s.Networks(ctx, region)
	if err != nil {
		return nil, err
	}
	subnets, err := s.Subnets(ctx, region)
	if err != nil {
		return nil, err
	}
	found, keys := []contract.Resource{}, map[string]string{}
	for _, n := range networks {
		if owned(n.Name, p.Installation, "") {
			keys[n.Name] = networkResource(n, region, p.Key).Key
		}
	}
	for _, one := range subnets {
		if owned(one.Name, p.Installation, p.Key) {
			found = append(found, *subnetResource(one, region, cmp.Or(p.Key, keys[one.Name])))
		}
	}
	for _, n := range networks {
		if owned(n.Name, p.Installation, p.Key) {
			found = append(found, *networkResource(n, region, p.Key))
		}
	}
	return found, nil
}

// deleteState remembers what was already asked to go: from then on, not
// finding it means it is gone, however recent it is.
type deleteState struct {
	Asked map[string]bool `json:"asked,omitempty"`
}

type deletion = steps.Op[contract.DeleteResourcesParams, deleteState]

var deleteResources = flow("read", map[string]action[contract.DeleteResourcesParams, deleteState]{
	"read": func(_ context.Context, _ *openstack.Session, op *deletion) (steps.Next, error) {
		for _, r := range op.Params.Resources {
			if !slices.Contains(order, r.Type) {
				return steps.Next{}, protocol.Invalid("resources", "This module does not know how to delete a %s.", r.Type)
			}
		}
		op.Resources = op.Params.Resources
		return steps.Go("do"), nil
	},
	"do": func(ctx context.Context, s *openstack.Session, op *deletion) (steps.Next, error) {
		for _, t := range order {
			for i := range op.Resources {
				if op.Resources[i].Type == t {
					return remove(ctx, s, op, &op.Resources[i])
				}
			}
		}
		return steps.Finish(nil), nil
	},
})

// remove deletes one thing and goes on once the provider no longer shows it.
func remove(ctx context.Context, s *openstack.Session, op *deletion, r *contract.Resource) (steps.Next, error) {
	there, ours, ask, err := look(ctx, s, op.Installation, *r)
	if err != nil {
		return steps.Next{}, err
	}
	switch {
	case !there && op.Young(r, settle) && !op.State.Asked[r.ID]:
		return steps.Wait(pace, patient, "Waiting for the provider to show what to delete", nil), nil
	case !there:
		op.Forget(r.Type, r.ID)
		return steps.Go("do"), nil
	case !ours:
		return steps.Next{}, protocol.Errorf(protocol.InvalidRequest, "%s does not belong to this installation of Flui.", r.ID)
	}
	if ask != nil {
		if err := module.Gone(ask()); err != nil {
			return steps.Next{}, err
		}
		if op.State.Asked == nil {
			op.State.Asked = map[string]bool{}
		}
		op.State.Asked[r.ID] = true
	}
	return steps.Wait(pace, patient, "Deleting what was made", protocol.Errorf(protocol.Conflict, "OVHcloud did not delete everything in time.")), nil
}

// look says whether a resource is there, whether it is this installation's,
// and how to ask for its deletion, when that makes sense now.
func look(ctx context.Context, s *openstack.Session, installation string, r contract.Resource) (there, ours bool, ask func() error, err error) {
	switch r.Type {
	case contract.TypeServer:
		return lookServer(ctx, s, installation, r)
	case contract.TypeVolume:
		return lookVolume(ctx, s, installation, r)
	case contract.TypeSubnet:
		region, id := module.Split(r.Ref)
		n, region, err := module.Locate(ctx, module.Search(s.Regions(openstack.Network), region), func(ctx context.Context, region string) (openstack.SubnetInfo, error) {
			return s.SubnetByID(ctx, region, id)
		})
		return region != "", owned(n.Name, installation, ""), func() error { return s.DeleteSubnet(ctx, region, n.ID) }, err
	default:
		n, region, err := whereIsNetwork(ctx, s, r.Ref)
		return region != "", owned(n.Name, installation, ""), func() error { return s.DeleteNetwork(ctx, region, n.ID) }, err
	}
}

func lookServer(ctx context.Context, s *openstack.Session, installation string, r contract.Resource) (there, ours bool, ask func() error, err error) {
	o, region, err := whereIsServer(ctx, s, r.Ref)
	if err != nil || region == "" {
		return false, false, nil, err
	}
	if status(o) != contract.ServerDeleting {
		ask = func() error { return s.DeleteServer(ctx, region, o.ID) }
	}
	return true, module.Has(o.Metadata, contract.Labels{contract.LabelInstallation: installation}), ask, nil
}

func lookVolume(ctx context.Context, s *openstack.Session, installation string, r contract.Resource) (there, ours bool, ask func() error, err error) {
	v, region, err := whereIsVolume(ctx, s, r.Ref)
	if err != nil || region == "" {
		return false, false, nil, err
	}
	return true, module.Has(v.Metadata, contract.Labels{contract.LabelInstallation: installation}), func() error {
		if free, err := release(ctx, s, region, v); err != nil || !free {
			return err
		}
		return s.DeleteVolume(ctx, region, v.ID)
	}, nil
}

// deleteServer leaves the server's volumes alone: Flui deletes them on their
// own when they have to go.
var deleteServer = flow("do", map[string]action[contract.RefParams, none]{
	"do": func(ctx context.Context, s *openstack.Session, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		o, region, err := whereIsServer(ctx, s, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if region == "" {
			return steps.Finish(nil), nil
		}
		if status(o) != contract.ServerDeleting {
			if err := module.Gone(s.DeleteServer(ctx, region, o.ID)); err != nil {
				return steps.Next{}, err
			}
		}
		return steps.Wait(pace, patient, "Deleting the server", tooSlow("The server was not deleted in time.")), nil
	},
})

package google

import (
	"context"
	"slices"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// kind is one sort of thing: how to find it and how to delete it.
type kind struct {
	is   contract.ResourceType
	find func(ctx context.Context, a account) ([]found, error)
}

// found is a thing with the way to make it go.
type found struct {
	thing
	drop func(ctx context.Context, s *state) error
}

func finder[T any](list func(a account) func(ctx context.Context) ([]T, error), convert func(T) thing, drop func(a account, one T) func(ctx context.Context, s *state) error) func(context.Context, account) ([]found, error) {
	return func(ctx context.Context, a account) ([]found, error) {
		all, err := list(a)(ctx)
		out := []found{}
		for _, one := range all {
			out = append(out, found{convert(one), drop(a, one)})
		}
		return out, err
	}
}

type dropping = func(ctx context.Context, s *state) error

// kinds are in the order in which things can go: what uses another goes first.
var kinds = []kind{
	{contract.TypeServer, finder(func(a account) func(context.Context) ([]*compute.Instance, error) { return a.servers }, ofServer,
		func(a account, i *compute.Instance) dropping {
			return func(ctx context.Context, s *state) error { return a.dropServer(ctx, s, i) }
		})},
	{contract.TypeVolume, finder(func(a account) func(context.Context) ([]*compute.Disk, error) { return a.disks }, ofDisk,
		func(a account, d *compute.Disk) dropping {
			return func(ctx context.Context, s *state) error {
				if free, err := a.release(ctx, s, d); err != nil || !free {
					return err
				}
				return a.dropDisk(ctx, s, d)
			}
		})},
	{contract.TypeAddress, finder(func(a account) func(context.Context) ([]*compute.Address, error) { return a.addresses }, ofAddress,
		func(a account, at *compute.Address) dropping {
			return func(ctx context.Context, s *state) error { return a.dropAddress(ctx, s, at) }
		})},
	{contract.TypeFirewall, finder(func(a account) func(context.Context) ([]*compute.Firewall, error) { return a.walls }, ofWall,
		func(a account, f *compute.Firewall) dropping {
			return func(ctx context.Context, s *state) error { return a.dropFirewall(ctx, s, f) }
		})},
	{contract.TypeSubnet, finder(func(a account) func(context.Context) ([]*compute.Subnetwork, error) { return a.subnets }, ofSubnet,
		func(a account, one *compute.Subnetwork) dropping {
			return func(ctx context.Context, s *state) error {
				return going(s, func() (*compute.Operation, error) {
					return a.Subnetworks.Delete(a.project, last(one.Region), digits(one.Id)).Context(ctx).Do()
				})
			}
		})},
	{contract.TypeNetwork, finder(func(a account) func(context.Context) ([]*compute.Network, error) { return a.networks }, ofNetwork,
		func(a account, n *compute.Network) dropping {
			return func(ctx context.Context, s *state) error { return a.dropNetwork(ctx, s, n) }
		})},
}

func findResources(ctx context.Context, c *protocol.Connection, p contract.FindParams) (contract.FindResult, error) {
	out := contract.FindResult{Resources: []contract.Resource{}}
	if p.Installation == "" {
		return out, protocol.Invalid("installation", "Say which installation of Flui to look for.")
	}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	want := contract.Labels{contract.LabelInstallation: p.Installation}
	if p.Key != "" {
		want[contract.LabelKey] = p.Key
	}
	all := make([][]found, len(kinds))
	reads := []func(ctx context.Context) error{}
	for i, k := range kinds {
		reads = append(reads, func(ctx context.Context) (err error) {
			all[i], err = k.find(ctx, a)
			return err
		})
	}
	if err := module.Together(ctx, reads...); err != nil {
		return out, err
	}
	for _, one := range slices.Concat(all...) {
		if one.carries(want) {
			out.Resources = append(out.Resources, *one.resource())
		}
	}
	return out, nil
}

// kindOf is one the first step already knows.
func kindOf(t contract.ResourceType) kind {
	return kinds[slices.IndexFunc(kinds, func(k kind) bool { return k.is == t })]
}

func leavingOrder() []contract.ResourceType {
	out := []contract.ResourceType{}
	for _, k := range kinds {
		out = append(out, k.is)
	}
	return out
}

type deletion = steps.Op[contract.DeleteResourcesParams, state]

var deleteResources = flow("read", map[string]action[contract.DeleteResourcesParams]{
	"read": func(_ context.Context, _ account, op *deletion) (steps.Next, error) {
		for _, r := range op.Params.Resources {
			if !slices.ContainsFunc(kinds, func(k kind) bool { return k.is == r.Type }) {
				return steps.Next{}, protocol.Invalid("resources", "This module does not know how to delete a %s.", r.Type)
			}
		}
		op.Resources = op.Params.Resources
		return steps.Go("do"), nil
	},
	"do": func(ctx context.Context, a account, op *deletion) (steps.Next, error) {
		var all []found
		return steps.Drain(op, "do", leavingOrder(), func(r *contract.Resource) (steps.Next, error) {
			if all == nil {
				var err error
				if all, err = kindOf(r.Type).find(ctx, a); err != nil {
					return steps.Next{}, err
				}
			}
			return remove(ctx, op, all, r)
		})
	},
})

// remove deletes one thing and goes on once Google no longer shows it.
func remove(ctx context.Context, op *deletion, all []found, r *contract.Resource) (steps.Next, error) {
	there, err := byID(ctx, r.Ref, string(r.Type), func(context.Context) ([]found, error) { return all, nil }, func(f found) thing { return f.thing })
	if protocol.Is(err, protocol.NotFound) {
		if op.Young(r, settle) && !op.State.Asked[r.ID] {
			return waiting("Waiting for Google Cloud to show what to delete"), nil
		}
		op.Forget(r.Type, r.ID)
		return steps.Go("do"), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	if there.labels[contract.LabelInstallation] != op.Installation {
		return steps.Next{}, foreign(r.ID)
	}
	if err := there.drop(ctx, &op.State); err != nil {
		return steps.Next{}, err
	}
	if op.State.Asked == nil {
		op.State.Asked = map[string]bool{}
	}
	op.State.Asked[r.ID] = true
	return working(op, "Deleting what was made"), nil
}

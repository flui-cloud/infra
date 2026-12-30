package azure

import (
	"context"
	"slices"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"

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
	drop func(ctx context.Context) error
}

func finder[T any](list func(a account, ctx context.Context) ([]*T, error), of func(*T) thing, drop func(a account, ctx context.Context, one *T) error) func(context.Context, account) ([]found, error) {
	return func(ctx context.Context, a account) ([]found, error) {
		all, err := list(a, ctx)
		out := []found{}
		for _, one := range all {
			out = append(out, found{of(one), func(ctx context.Context) error { return drop(a, ctx, one) }})
		}
		return out, err
	}
}

func dropping[T any](drop func(a account, ctx context.Context, t thing) error, of func(*T) thing) func(a account, ctx context.Context, one *T) error {
	return func(a account, ctx context.Context, one *T) error { return drop(a, ctx, of(one)) }
}

// kinds are in the order in which things can go: what uses another goes first.
var kinds = []kind{
	{contract.TypeServer, finder(account.allServers, ofServer, func(a account, ctx context.Context, listed *armcompute.VirtualMachine) error {
		v, err := a.vm(ctx, value(listed.Name))
		if err != nil {
			return module.Gone(err)
		}
		return a.dropServer(ctx, v)
	})},
	{contract.TypeInterface, finder(account.allCards, ofCard, dropping(account.dropCard, ofCard))},
	{contract.TypeVolume, finder(account.allVolumes, ofDisk, func(a account, ctx context.Context, d *armcompute.Disk) error {
		if value(d.ManagedBy) != "" {
			return a.part(ctx, d)
		}
		return a.dropVolume(ctx, ofDisk(d))
	})},
	{contract.TypeAddress, finder(account.allAddresses, ofAddress, dropping(account.dropAddress, ofAddress))},
	{contract.TypeFirewall, finder(account.allWalls, ofWall, dropping(account.dropFirewall, ofWall))},
	{contract.TypeNetwork, finder(account.allNetworks, ofNetwork, dropping(account.dropNetwork, ofNetwork))},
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

// remove deletes one thing and goes on once Azure no longer shows it.
func remove(ctx context.Context, op *deletion, all []found, r *contract.Resource) (steps.Next, error) {
	_, id := module.Split(r.Ref)
	at := slices.IndexFunc(all, func(f found) bool { return f.id == id })
	if at < 0 {
		if op.Young(r, settle) && !op.State.Asked[r.ID] {
			return waiting("Waiting for Azure to show what to delete"), nil
		}
		op.Forget(r.Type, r.ID)
		return steps.Go("do"), nil
	}
	if all[at].labels[contract.LabelInstallation] != op.Installation {
		return steps.Next{}, foreign(r.ID)
	}
	op.State.ask(r.ID)
	return upTo(unheard, "Deleting what was made"), all[at].drop(ctx)
}

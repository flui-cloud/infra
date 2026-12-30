package oracle

import (
	"context"
	"slices"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// kind is one sort of thing: how to find it and how to delete it.
type kind struct {
	is   contract.ResourceType
	list func(r region) func(ctx context.Context) ([]thing, error)
	drop func(ctx context.Context, r region, id string) error
}

// kinds are in the order in which things can go: what uses another goes first.
var kinds = []kind{
	{contract.TypeServer, func(r region) func(context.Context) ([]thing, error) { return things(r.servers, r.ofServer) },
		func(ctx context.Context, r region, id string) error { return r.dropServer(ctx, id) }},
	{contract.TypeVolume, func(r region) func(context.Context) ([]thing, error) { return things(r.volumes, r.ofVolume) },
		func(ctx context.Context, r region, id string) error {
			joins, err := r.joins(ctx)
			if err != nil {
				return err
			}
			if on := joinOf(joins, &id); on != nil {
				return r.part(ctx, on)
			}
			return r.dropVolume(ctx, id)
		}},
	{contract.TypeAddress, func(r region) func(context.Context) ([]thing, error) { return things(r.addresses, r.ofAddress) },
		func(ctx context.Context, r region, id string) error { return r.dropAddress(ctx, id) }},
	{contract.TypeFirewall, func(r region) func(context.Context) ([]thing, error) { return things(r.walls, r.ofWall) },
		func(ctx context.Context, r region, id string) error { return r.dropFirewall(ctx, id) }},
	{contract.TypeSubnet, func(r region) func(context.Context) ([]thing, error) { return things(r.subnets, r.ofSubnet) },
		func(ctx context.Context, r region, id string) error { return r.dropSubnet(ctx, id) }},
	{contract.TypeGateway, func(r region) func(context.Context) ([]thing, error) { return things(r.gateways, r.ofGateway) },
		func(ctx context.Context, r region, id string) error {
			all, err := r.gateways(ctx)
			if at := slices.IndexFunc(all, func(g core.InternetGateway) bool { return value(g.Id) == id }); at >= 0 {
				return r.dropGateway(ctx, all[at])
			}
			return err
		}},
	{contract.TypeNetwork, func(r region) func(context.Context) ([]thing, error) { return things(r.networks, r.ofNetwork) },
		func(ctx context.Context, r region, id string) error { return r.dropNetwork(ctx, id) }},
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
	all := make([][]thing, len(kinds))
	reads := []func(ctx context.Context) error{}
	for i, k := range kinds {
		reads = append(reads, func(ctx context.Context) (err error) {
			all[i], err = everywhere(ctx, a, func(ctx context.Context, r region) ([]thing, error) { return k.list(r)(ctx) })
			return err
		})
	}
	if err := module.Together(ctx, reads...); err != nil {
		return out, err
	}
	for _, t := range slices.Concat(all...) {
		if t.carries(want) {
			out.Resources = append(out.Resources, *t.resource())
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
		return steps.Drain(op, "do", leavingOrder(), func(r *contract.Resource) (steps.Next, error) { return remove(ctx, a, op, kindOf(r.Type), r) })
	},
})

// remove deletes one thing and goes on once Oracle no longer shows it.
func remove(ctx context.Context, a account, op *deletion, k kind, one *contract.Resource) (steps.Next, error) {
	there, r, err := where(ctx, a, one.Ref, string(k.is), func(ctx context.Context, r region) ([]thing, error) { return k.list(r)(ctx) }, func(t thing) *string { return &t.id })
	if protocol.Is(err, protocol.NotFound) {
		if op.Young(one, settle) && !op.State.Asked[one.ID] {
			return waiting("Waiting for Oracle Cloud to show what to delete"), nil
		}
		op.Forget(one.Type, one.ID)
		return steps.Go("do"), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	if there.labels[contract.LabelInstallation] != op.Installation {
		return steps.Next{}, foreign(one.ID)
	}
	op.State.ask(one.ID)
	if !there.leaving {
		err = k.drop(ctx, r, there.id)
	}
	return waiting("Deleting what was made"), err
}

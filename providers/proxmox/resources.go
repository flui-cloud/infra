package proxmox

import (
	"context"
	"slices"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// unmarked are the servers being made whose notes cannot be read yet.
func unmarked(all []thing) bool {
	return slices.ContainsFunc(all, func(t thing) bool { return t.Lock == "create" && t.Tags == "" })
}

func pause(ctx context.Context) error {
	select {
	case <-time.After(pace):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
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
	for range inARow {
		all, err := a.servers(ctx)
		if err != nil {
			return out, err
		}
		if !unmarked(all) {
			break
		}
		if err := pause(ctx); err != nil {
			return out, err
		}
	}
	want := contract.Labels{contract.LabelInstallation: p.Installation}
	if p.Key != "" {
		want[contract.LabelKey] = p.Key
	}
	all, err := a.ours(ctx)
	for _, s := range all {
		if err == nil && s.carries(want) {
			out.Resources = append(out.Resources, *s.resource())
		}
	}
	return out, err
}

type deletion = steps.Op[contract.DeleteResourcesParams, state]

var deleteResources = flow("read", map[string]action[contract.DeleteResourcesParams]{
	"read": func(_ context.Context, _ account, op *deletion) (steps.Next, error) {
		for _, r := range op.Params.Resources {
			if r.Type != contract.TypeServer {
				return steps.Next{}, protocol.Invalid("resources", "This module does not know how to delete a %s.", r.Type)
			}
		}
		op.Resources = op.Params.Resources
		return steps.Go("do"), nil
	},
	"do": func(ctx context.Context, a account, op *deletion) (steps.Next, error) {
		if op.State.Tasks == nil {
			op.State.Tasks = map[string]string{}
		}
		return steps.Drain(op, "do", []contract.ResourceType{contract.TypeServer}, func(r *contract.Resource) (steps.Next, error) {
			op.State.Task = op.State.Tasks[r.ID]
			next, err := removeOne(ctx, a, op, r)
			op.State.Tasks[r.ID] = op.State.Task
			return next, err
		})
	},
})

// removeOne takes one server away and goes on once Proxmox no longer shows it.
func removeOne(ctx context.Context, a account, op *deletion, r *contract.Resource) (steps.Next, error) {
	s, err := a.server(ctx, r.Ref)
	if protocol.Is(err, protocol.NotFound) {
		if op.Young(r, settle) && !op.State.Asked[r.ID] {
			return waiting("Waiting for Proxmox to show what to delete"), nil
		}
		op.Forget(r.Type, r.ID)
		return steps.Go("do"), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	if s.Labels[contract.LabelInstallation] != op.Installation {
		return steps.Next{}, foreign(s.id())
	}
	op.State.ask(r.ID)
	return remove(ctx, a, op, s)
}

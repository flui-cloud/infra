package vultr

import (
	"context"
	"time"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// deleteServer leaves the server's volumes alone: Flui deletes them on their
// own when they have to go.
var deleteServer = deleting(serverKind, "server", nil)

type powerState struct {
	After int64 `json:"after,omitempty"`
}

type switching = steps.Op[contract.PowerParams, powerState]

func onServer(do func(ctx context.Context, a account, i *govultr.Instance, op *switching) (steps.Next, error)) action[contract.PowerParams, powerState] {
	return func(ctx context.Context, a account, op *switching) (steps.Next, error) {
		_, id := module.Split(op.Params.Ref)
		i, err := a.instance(ctx, id)
		if err != nil {
			return steps.Next{}, err
		}
		return do(ctx, a, i, op)
	}
}

var power = flow("ask", map[string]action[contract.PowerParams, powerState]{
	"ask": onServer(func(ctx context.Context, a account, i *govultr.Instance, op *switching) (steps.Next, error) {
		var do func(ctx context.Context, id string) error
		switch op.Params.To {
		case "on":
			if i.PowerStatus != "running" {
				do = a.Instance.Start
			}
		case "off":
			if i.PowerStatus != "stopped" {
				do = a.Instance.Halt
			}
		case "reboot":
			do = a.Instance.Reboot
			op.State.After = time.Now().Add(pace).UnixMilli()
		default:
			return steps.Next{}, protocol.Invalid("to", "A server can be turned on, off or rebooted.")
		}
		if do == nil {
			return steps.Go("wait"), nil
		}
		return steps.Go("wait"), told(ctx, func(ctx context.Context) error { return do(ctx, i.ID) })
	}),
	"wait": onServer(func(ctx context.Context, a account, i *govultr.Instance, op *switching) (steps.Next, error) {
		want := contract.ServerRunning
		if op.Params.To == "off" {
			want = contract.ServerStopped
		}
		if status(i) != want || time.Now().UnixMilli() < op.State.After {
			return waiting("Waiting for the server", "The server did not get there in time."), nil
		}
		blocks, err := a.blocks(ctx)
		return steps.Finish(toServer(i, blocks)), err
	}),
})

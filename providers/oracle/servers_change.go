package oracle

import (
	"context"
	"time"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

func (r region) dropServer(ctx context.Context, id string) error {
	_, err := r.compute.TerminateInstance(ctx, core.TerminateInstanceRequest{InstanceId: &id, PreserveBootVolume: new(false)})
	return going(err)
}

// deleteServer leaves the server's volumes alone: Flui deletes them on their
// own when they have to go. A fixed address goes with it: an account has few.
var deleteServer = flow("do", map[string]action[contract.RefParams]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
		i, r, err := a.server(ctx, op.Params.Ref)
		if protocol.Is(err, protocol.NotFound) {
			return steps.Go("address"), nil
		}
		if err != nil || i.LifecycleState == core.InstanceLifecycleStateTerminating {
			return waiting("Deleting the server"), err
		}
		return waiting("Deleting the server"), r.dropServer(ctx, value(i.Id))
	},
	"address": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
		_, server := module.Split(op.Params.Ref)
		left, err := everywhere(ctx, a, func(ctx context.Context, r region) ([]string, error) {
			all, err := r.addresses(ctx)
			here := []string{}
			for _, at := range all {
				if at.FreeformTags[serverTag] != server || r.ofAddress(at).labels[contract.LabelManagedBy] != contract.ManagedByFlui {
					continue
				}
				// A move cut short leaves it on another server, which goes on
				// answering there.
				if on, err := r.holder(ctx, at); err != nil || on != "" && on != server {
					if err != nil {
						return nil, err
					}
					continue
				}
				here = append(here, value(at.Id))
				if err := r.dropAddress(ctx, value(at.Id)); err != nil {
					return nil, err
				}
			}
			return here, err
		})
		if err != nil || len(left) == 0 {
			return steps.Finish(nil), err
		}
		return waiting("Giving back the address"), nil
	},
})

// powered says what to ask for, and whether the server has to be left alone
// first.
func powered(to string, i core.Instance) (ask core.InstanceActionActionEnum, wait bool, err error) {
	switch to {
	case "on":
		if i.LifecycleState == core.InstanceLifecycleStateStopped {
			return core.InstanceActionActionStart, false, nil
		}
		return "", i.LifecycleState == core.InstanceLifecycleStateStopping, nil
	case "off":
		switch i.LifecycleState {
		case core.InstanceLifecycleStateRunning:
			return core.InstanceActionActionSoftstop, false, nil
		case core.InstanceLifecycleStateProvisioning, core.InstanceLifecycleStateStarting:
			return "", true, nil
		}
		return "", false, nil
	case "reboot":
		switch i.LifecycleState {
		case core.InstanceLifecycleStateRunning:
			return core.InstanceActionActionSoftreset, false, nil
		case core.InstanceLifecycleStateStarting, core.InstanceLifecycleStateStopping:
			// It may be the reboot an earlier try asked for. Asked again with
			// the same token, there is no second one.
			return "", true, nil
		default:
			return "", false, protocol.Errorf(protocol.Conflict, "The server is not running, so it cannot be rebooted.")
		}
	}
	return "", false, protocol.Invalid("to", "A server can be turned on, off or rebooted.")
}

var power = creating("ask", map[string]action[contract.PowerParams]{
	"ask": func(ctx context.Context, a account, op *steps.Op[contract.PowerParams, state]) (steps.Next, error) {
		i, r, err := a.server(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		ask, wait, err := powered(op.Params.To, i)
		if wait || err != nil {
			return within(shutting, "Waiting for the server"), err
		}
		if ask == "" {
			return steps.Go("wait"), nil
		}
		_, err = r.compute.InstanceAction(ctx, core.InstanceActionRequest{InstanceId: i.Id, Action: ask, OpcRetryToken: token(op, op.Params.To)})
		// A server goes on being shown as it was for a moment.
		op.State.After = time.Now().Add(2 * pace).UnixMilli()
		return steps.Go("wait"), said(err)
	},
	"wait": func(ctx context.Context, a account, op *steps.Op[contract.PowerParams, state]) (steps.Next, error) {
		i, r, err := a.server(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		wanted, doing := core.InstanceLifecycleStateRunning, "Waiting for the server to start"
		if op.Params.To == "off" {
			wanted, doing = core.InstanceLifecycleStateStopped, "Waiting for the server to stop"
		}
		if i.LifecycleState != wanted || time.Now().UnixMilli() < op.State.After {
			return within(shutting, doing), nil
		}
		out, err := r.fullServer(ctx, i)
		return steps.Finish(out), err
	},
})

package azure

import (
	"context"
	"slices"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v13"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const listening = "Waiting for the system of the server to come up"

// dropServer asks for one read with its view of the moment to go.
func (a account) dropServer(ctx context.Context, v *armcompute.VirtualMachine) error {
	t := ofServer(v)
	if t.state == deleting || comingUp(v) {
		return nil
	}
	_, err := a.vms.BeginDelete(ctx, a.group, t.name, nil)
	return going(err)
}

// deleteServer leaves the server's volumes alone: Flui deletes them on their
// own when they have to go. Its card and its address go with it, or the address
// would go on costing money with nothing behind it.
var deleteServer = flow("do", map[string]action[contract.RefParams]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
		v, err := byRef(ctx, op.Params.Ref, "server", a.vm, ofServer)
		if protocol.Is(err, protocol.NotFound) {
			return steps.Go("parts"), nil
		}
		if err != nil {
			return steps.Next{}, err
		}
		return upTo(unheard, "Deleting the server"), a.dropServer(ctx, v)
	},
	"parts": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
		_, server := module.Split(op.Params.Ref)
		var cards []*armnetwork.Interface
		var addresses []*armnetwork.PublicIPAddress
		if err := module.Together(ctx, module.Into(&cards, a.allCards), module.Into(&addresses, a.allAddresses)); err != nil {
			return steps.Next{}, err
		}
		left := 0
		for _, c := range cards {
			if t := ofCard(c); ownedBy(t, server) {
				left++
				if err := a.dropCard(ctx, t); err != nil {
					return steps.Next{}, err
				}
			}
		}
		if left > 0 {
			return waiting("Deleting the network card"), nil
		}
		for _, p := range addresses {
			// A move cut short leaves it on another server, which goes on
			// answering there.
			elsewhere := slices.ContainsFunc(cards, func(c *armnetwork.Interface) bool { return leaf(c.Name) == cardUnder(p) })
			if t := ofAddress(p); ownedBy(t, server) && !elsewhere {
				left++
				if err := a.dropAddress(ctx, t); err != nil {
					return steps.Next{}, err
				}
			}
		}
		if left > 0 {
			return waiting("Giving back the address"), nil
		}
		return steps.Finish(nil), nil
	},
})

type powering = steps.Op[contract.PowerParams, state]

var power = flow("ask", map[string]action[contract.PowerParams]{
	"ask": func(ctx context.Context, a account, op *powering) (steps.Next, error) {
		v, err := byRef(ctx, op.Params.Ref, "server", a.vm, ofServer)
		if err != nil {
			return steps.Next{}, err
		}
		name, now := value(v.Name), powerOf(v)
		switch op.Params.To {
		case "on":
			switch now {
			case "stopping", "deallocating":
				return upTo(unheard, "Waiting for the server to stop"), nil
			case "stopped", "deallocated":
				_, err = a.vms.BeginStart(ctx, a.group, name, nil)
			}
		case "off":
			// Only turned off, a server goes on being billed: this also gives
			// back the machine it was on.
			if comingUp(v) {
				return waiting(listening), nil
			}
			if now != "deallocating" && now != "deallocated" {
				_, err = a.vms.BeginDeallocate(ctx, a.group, name, nil)
			}
		case "reboot":
			if now != "running" {
				return steps.Next{}, protocol.Errorf(protocol.Conflict, "The server is not running, so it cannot be rebooted.")
			}
			if s := ofServer(v).state; s != succeeded && s != failed {
				if op.Attempt > 1 {
					// It is the reboot an earlier try asked for.
					op.State.ask("reboot")
				}
				return upTo(unheard, "Waiting for the server"), nil
			}
			if op.State.Asked["reboot"] {
				return steps.Go("wait"), nil
			}
			if comingUp(v) {
				return waiting(listening), nil
			}
			_, err = a.vms.BeginRestart(ctx, a.group, name, nil)
			op.State.After = time.Now().Add(2 * pace).UnixMilli()
		default:
			return steps.Next{}, protocol.Invalid("to", "A server can be turned on, off or rebooted.")
		}
		return steps.Go("wait"), said(err)
	},
	"wait": func(ctx context.Context, a account, op *powering) (steps.Next, error) {
		v, err := byRef(ctx, op.Params.Ref, "server", a.vm, ofServer)
		if err != nil {
			return steps.Next{}, err
		}
		now, state := powerOf(v), ofServer(v).state
		if op.Params.To == "off" {
			if now != "deallocated" {
				return upTo(unheard, "Waiting for the server to stop"), nil
			}
		} else if now != "running" || state != succeeded && state != failed || time.Now().UnixMilli() < op.State.After {
			if err := lost(op.Params.To, now, v); err != nil {
				return steps.Next{}, err
			}
			return upTo(unheard, "Waiting for the server to start"), nil
		}
		out, err := a.fullServer(ctx, v)
		return steps.Finish(out), err
	},
})

// lost is a start that Azure accepted and then could not do: there was no room
// for the machine any more.
func lost(to, now string, v *armcompute.VirtualMachine) error {
	if to == "on" && now == "deallocated" && ofServer(v).state == failed {
		return broken(v)
	}
	return nil
}

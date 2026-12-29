package google

import (
	"context"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

func (a account) dropServer(ctx context.Context, s *state, i *compute.Instance) error {
	return going(s, func() (*compute.Operation, error) {
		return a.Instances.Delete(a.project, last(i.Zone), digits(i.Id)).Context(ctx).Do()
	})
}

// deleteServer leaves the server's volumes alone: Flui deletes them on their
// own when they have to go. A fixed address goes with it, or it would go on
// costing money with nothing behind it.
var deleteServer = flow("do", map[string]action[contract.RefParams]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
		i, err := byID(ctx, op.Params.Ref, "server", a.servers, ofServer)
		if protocol.Is(err, protocol.NotFound) {
			return steps.Go("address"), nil
		}
		if err != nil {
			return steps.Next{}, err
		}
		return working(op, "Deleting the server"), a.dropServer(ctx, &op.State, i)
	},
	"address": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
		all, err := a.leaving(ctx, op.Params.Ref)
		if err != nil || len(all) == 0 {
			return steps.Finish(nil), err
		}
		for _, at := range all {
			if err := a.dropAddress(ctx, &op.State, at); err != nil {
				return steps.Next{}, err
			}
		}
		return working(op, "Giving back the address"), nil
	},
})

// rebooted marks a reboot already asked for: nothing about the server shows it.
const rebooted = "reboot"

var power = flow("ask", map[string]action[contract.PowerParams]{
	"ask": func(ctx context.Context, a account, op *steps.Op[contract.PowerParams, state]) (steps.Next, error) {
		i, err := byID(ctx, op.Params.Ref, "server", a.servers, ofServer)
		if err != nil {
			return steps.Next{}, err
		}
		zone, id := last(i.Zone), digits(i.Id)
		var ask func() (*compute.Operation, error)
		switch op.Params.To {
		case "on":
			switch i.Status {
			case "STOPPING", "PENDING_STOP", "SUSPENDING":
				return waiting("Waiting for the server to stop"), nil
			case "TERMINATED":
				ask = func() (*compute.Operation, error) { return a.Instances.Start(a.project, zone, id).Context(ctx).Do() }
			case "SUSPENDED":
				ask = func() (*compute.Operation, error) { return a.Instances.Resume(a.project, zone, id).Context(ctx).Do() }
			}
		case "off":
			switch i.Status {
			case "RUNNING", "PROVISIONING", "STAGING":
				ask = func() (*compute.Operation, error) { return a.Instances.Stop(a.project, zone, id).Context(ctx).Do() }
			}
		case "reboot":
			if op.State.Asked[rebooted] {
				break
			}
			if i.Status != "RUNNING" {
				return steps.Next{}, protocol.Errorf(protocol.Conflict, "The server is not running, so it cannot be rebooted.")
			}
			op.State.Asked = map[string]bool{rebooted: true}
			// The way that does not lose an ordinary address.
			ask = func() (*compute.Operation, error) { return a.Instances.Reset(a.project, zone, id).Context(ctx).Do() }
		default:
			return steps.Next{}, protocol.Invalid("to", "A server can be turned on, off or rebooted.")
		}
		if ask == nil {
			return steps.Go("wait"), nil
		}
		// Still in this step, so that it can ask again if the work fails.
		return working(op, "Waiting for the server"), op.State.begun(ask())
	},
	"wait": func(ctx context.Context, a account, op *steps.Op[contract.PowerParams, state]) (steps.Next, error) {
		i, err := byID(ctx, op.Params.Ref, "server", a.servers, ofServer)
		if err != nil {
			return steps.Next{}, err
		}
		if op.Params.To == "off" {
			if i.Status != "TERMINATED" && i.Status != "SUSPENDED" {
				return waiting("Waiting for the server to stop"), nil
			}
		} else if i.Status != "RUNNING" || way(i) != nil && way(i).NatIP == "" {
			return waiting("Waiting for the server to start"), nil
		}
		out, err := a.fullServer(ctx, i)
		return steps.Finish(out), err
	},
})

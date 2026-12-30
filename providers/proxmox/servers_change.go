package proxmox

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// off are the ways to turn a server off: at once, or after asking the system.
var off = map[bool][2]string{true: {"/status/stop", ""}, false: {"/status/shutdown", "forceStop"}}

func turnOff[P any](ctx context.Context, a account, op *steps.Op[P, state], s server, atOnce bool) (steps.Next, error) {
	form := url.Values{}
	if how := off[atOnce]; how[1] != "" {
		form.Set(how[1], "1")
		form.Set("timeout", "90")
	}
	return asking(ctx, a, op, http.MethodPost, s.path()+off[atOnce][0], form, "Waiting for the server to stop")
}

// remove takes a server away with its disks, once it is off.
func remove[P any](ctx context.Context, a account, op *steps.Op[P, state], s server) (steps.Next, error) {
	if s.config["protection"].on() {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "The server %s is protected in Proxmox, under its options. Take the protection off to delete it.", s.Name)
	}
	still, err := calm(ctx, a, op, s)
	if err != nil || !still {
		return waiting("Deleting the server"), err
	}
	now, err := a.now(ctx, s)
	if err != nil {
		return steps.Next{}, err
	}
	if now.Status != "stopped" {
		return turnOff(ctx, a, op, s, true)
	}
	return asking(ctx, a, op, http.MethodDelete, s.path(), url.Values{"purge": {"1"}}, "Deleting the server")
}

var deleteServer = flow("do", map[string]action[contract.RefParams]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
		s, err := a.server(ctx, op.Params.Ref)
		if protocol.Is(err, protocol.NotFound) {
			return steps.Finish(nil), nil
		}
		if err != nil {
			return steps.Next{}, err
		}
		return remove(ctx, a, op, s)
	},
})

type powering = steps.Op[contract.PowerParams, state]

var power = flow("do", map[string]action[contract.PowerParams]{
	"do": func(ctx context.Context, a account, op *powering) (steps.Next, error) {
		to := op.Params.To
		if to != "on" && to != "off" && to != "reboot" {
			return steps.Next{}, protocol.Invalid("to", "A server can be turned on, off or rebooted.")
		}
		s, err := a.server(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		still, err := calm(ctx, a, op, s)
		if err != nil {
			// The reboot was asked for and did not happen.
			delete(op.State.Asked, "reboot")
			if to == "reboot" && says(err, unheard) {
				return reboot(ctx, a, op, s, "/status/reset", url.Values{})
			}
			return steps.Next{}, err
		}
		if !still {
			if op.Attempt > 1 {
				// It may be what an earlier try asked for.
				op.State.ask("unsure")
			}
			return waiting("Waiting for Proxmox to finish something else"), nil
		}
		now, err := a.now(ctx, s)
		if err != nil {
			return steps.Next{}, err
		}
		on := now.Status == "running"
		if to != "on" && on && !rebooted(op, now) && now.up() < booting {
			return waiting("Waiting for the system of the server to come up"), nil
		}
		switch {
		case to == "on" && !on:
			return asking(ctx, a, op, http.MethodPost, s.path()+"/status/start", url.Values{}, "Starting the server")
		case to == "off" && on:
			return turnOff(ctx, a, op, s, false)
		case to == "reboot" && !rebooted(op, now):
			if !on {
				return steps.Next{}, protocol.Errorf(protocol.Conflict, "The server is not running, so it cannot be rebooted.")
			}
			return reboot(ctx, a, op, s, "/status/reboot", url.Values{"timeout": {"90"}})
		}
		return steps.Finish(toServer(s, now)), nil
	},
})

func reboot(ctx context.Context, a account, op *powering, s server, how string, form url.Values) (steps.Next, error) {
	next, err := asking(ctx, a, op, http.MethodPost, s.path()+how, form, "Rebooting the server")
	if err == nil {
		op.State.ask("reboot")
	}
	return next, err
}

// rebooted is whether the server started after it was asked to. The answer can
// have got lost, but not the time it has been on for.
func rebooted(op *powering, now current) bool {
	if now.Status != "running" {
		return false
	}
	since := time.Since(time.UnixMilli(op.State.Since))
	lost := op.Params.To == "reboot" && (op.Attempt > 1 || op.State.Asked["unsure"])
	return op.State.Asked["reboot"] || lost && now.up() < since-time.Second
}

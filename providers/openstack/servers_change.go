package openstack

import (
	"context"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/remoteconsoles"
)

type askedState struct {
	Region string `json:"region,omitempty"`
	After  int64  `json:"after,omitempty"`
}

// power asks for a change once and waits for the status it leads to.
var power = flow("ask", map[string]action[contract.PowerParams, askedState]{
	"ask": func(ctx context.Context, a *account, op *steps.Op[contract.PowerParams, askedState]) (steps.Next, error) {
		o, region, err := a.whereIsServer(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if region == "" {
			return steps.Next{}, missing("server")
		}
		if err := a.turn(ctx, region, o.ID, o.Status, op.Params.To); err != nil {
			return steps.Next{}, err
		}
		op.State = askedState{Region: region, After: time.Now().Add(calm).UnixMilli()}
		return steps.Go("wait"), nil
	},
	"wait": func(ctx context.Context, a *account, op *steps.Op[contract.PowerParams, askedState]) (steps.Next, error) {
		_, id := module.Split(op.Params.Ref)
		o, err := a.Server(ctx, op.State.Region, id)
		if err != nil {
			return steps.Next{}, err
		}
		if o.Status == "ERROR" {
			return steps.Next{}, broken(o, op.State.Region)
		}
		want := "ACTIVE"
		if op.Params.To == "off" {
			want = "SHUTOFF"
		}
		if now() < op.State.After || o.TaskState != "" || o.Status != want {
			return steps.Wait(pace, patient, "Waiting for the server", tooSlow("The server did not get there in time.")), nil
		}
		out, err := a.describe(ctx, op.State.Region, o)
		return steps.Finish(out), err
	},
})

// turn leaves alone a server somebody put aside in the cloud: waking it up is a
// choice of theirs.
func (a *account) turn(ctx context.Context, region, id, status, to string) error {
	off := status == "SHUTOFF"
	switch status {
	case "PAUSED", "SUSPENDED", "SHELVED", "SHELVED_OFFLOADED", "RESCUE":
		return protocol.Errorf(protocol.Conflict, "The cloud shows this server as %s. Bring it back from there first.", status)
	case "REBOOT", "HARD_REBOOT":
		return nil
	}
	switch to {
	case "on":
		if off {
			return a.Start(ctx, region, id)
		}
	case "off":
		if !off {
			return a.Stop(ctx, region, id)
		}
	case "reboot":
		return a.Reboot(ctx, region, id)
	default:
		return protocol.Invalid("to", "A server can be turned on, off or rebooted.")
	}
	return nil
}

func console(ctx context.Context, c *protocol.Connection, p contract.ConsoleParams) (contract.ConsoleOutput, error) {
	var out contract.ConsoleOutput
	a, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	o, region, err := a.whereIsServer(ctx, p.Ref)
	if err != nil {
		return out, err
	}
	if region == "" {
		return out, missing("server")
	}
	lines := p.Lines
	if lines <= 0 {
		lines = 200
	}
	out.Text, err = a.Console(ctx, region, o.ID, lines)
	return out, err
}

// consoleURL tries the two screens a cloud can have. Which one is not written
// anywhere it can be read.
func consoleURL(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.ConsoleURL, error) {
	a, err := open(ctx, c)
	if err != nil {
		return contract.ConsoleURL{}, err
	}
	o, region, err := a.whereIsServer(ctx, p.Ref)
	if err != nil {
		return contract.ConsoleURL{}, err
	}
	if region == "" {
		return contract.ConsoleURL{}, missing("server")
	}
	if status(o) != contract.ServerRunning {
		return contract.ConsoleURL{}, protocol.Errorf(protocol.Conflict, "The server is not running.")
	}
	address, err := a.Screen(ctx, region, o.ID, remoteconsoles.ConsoleProtocolVNC, remoteconsoles.ConsoleTypeNoVNC)
	if absent(err) {
		address, err = a.Screen(ctx, region, o.ID, remoteconsoles.ConsoleProtocolSPICE, remoteconsoles.ConsoleTypeSPICEHTML5)
	}
	if absent(err) {
		err = protocol.Errorf(protocol.NotSupported, "This cloud has no console.")
	}
	return contract.ConsoleURL{URL: address}, err
}

// absent says that a cloud refuses a kind of console, and not that it has a
// problem.
func absent(err error) bool {
	return protocol.Is(err, protocol.InvalidRequest) || protocol.Is(err, protocol.NotFound) || protocol.Is(err, protocol.Conflict)
}

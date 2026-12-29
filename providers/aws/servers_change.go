package aws

import (
	"context"
	"encoding/base64"
	"net/url"
	"strings"
	"time"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// deleteServer leaves the server's volumes alone: Flui deletes them on their
// own when they have to go. A fixed address goes with it, or it would go on
// costing money with nothing behind it.
var deleteServer = flow("do", map[string]action[contract.RefParams, none]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		i, r, err := where(ctx, a, op.Params.Ref, instance)
		if err != nil {
			return steps.Next{}, err
		}
		if r.Name == "" {
			return steps.Go("address"), nil
		}
		if i.State != "shutting-down" {
			if err := module.Gone(r.Do(ctx, "TerminateInstances", url.Values{"InstanceId.1": {i.ID}}, nil)); err != nil {
				return steps.Next{}, err
			}
		}
		return waiting("Deleting the server", "The server was not deleted in time."), nil
	},
	"address": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		fixed, r, err := where(ctx, a, op.Params.Ref, func(ctx context.Context, r aws.EC2Region, id string) (aws.Address, error) {
			return aws.Only(r.Addresses(ctx, aws.Where("tag:"+serverTag, id), aws.Where("tag:"+contract.LabelManagedBy, contract.ManagedByFlui)))
		})
		if err != nil {
			return steps.Next{}, err
		}
		if r.Name == "" {
			return steps.Finish(nil), nil
		}
		return waiting("Giving back the address", "The address was not given back in time."),
			busy(r.Do(ctx, "ReleaseAddress", url.Values{"AllocationId": {fixed.ID}}, nil))
	},
})

type powerState struct {
	After int64 `json:"after,omitempty"`
}

var power = flow("ask", map[string]action[contract.PowerParams, powerState]{
	"ask": func(ctx context.Context, a account, op *steps.Op[contract.PowerParams, powerState]) (steps.Next, error) {
		i, r, err := where(ctx, a, op.Params.Ref, instance)
		if err != nil {
			return steps.Next{}, err
		}
		if r.Name == "" {
			return steps.Next{}, missing("server")
		}
		var do string
		switch op.Params.To {
		case "on":
			if i.State == "stopping" {
				return waiting("Waiting for the server to stop", "The server did not stop in time."), nil
			}
			if i.State == "stopped" {
				do = "StartInstances"
			}
		case "off":
			if i.State == "running" || i.State == "pending" {
				do = "StopInstances"
			}
		case "reboot":
			do = "RebootInstances"
			op.State.After = time.Now().Add(pace).UnixMilli()
		default:
			return steps.Next{}, protocol.Invalid("to", "A server can be turned on, off or rebooted.")
		}
		if do != "" {
			if err := r.Do(ctx, do, url.Values{"InstanceId.1": {i.ID}}, nil); err != nil {
				return steps.Next{}, err
			}
		}
		return steps.Go("wait"), nil
	},
	"wait": func(ctx context.Context, a account, op *steps.Op[contract.PowerParams, powerState]) (steps.Next, error) {
		i, r, err := where(ctx, a, op.Params.Ref, instance)
		if err != nil {
			return steps.Next{}, err
		}
		if r.Name == "" {
			return steps.Next{}, missing("server")
		}
		want := "running"
		if op.Params.To == "off" {
			want = "stopped"
		}
		if i.State != want || time.Now().UnixMilli() < op.State.After || want == "running" && i.Public == "" && i.Tags.Map()[hiddenTag] == "" {
			return waiting("Waiting for the server", "The server did not get there in time."), nil
		}
		return steps.Finish(toServer(i)), nil
	},
})

func console(ctx context.Context, c *protocol.Connection, p contract.ConsoleParams) (contract.ConsoleOutput, error) {
	var out contract.ConsoleOutput
	i, r, err := readServer(ctx, c, p.Ref)
	if err != nil {
		return out, err
	}
	var said struct {
		Output string `xml:"output"`
	}
	// Older machines only keep what was printed at the last start.
	if err := r.Do(ctx, "GetConsoleOutput", url.Values{"InstanceId": {i.ID}, "Latest": {"true"}}, &said); err != nil {
		if err := r.Do(ctx, "GetConsoleOutput", url.Values{"InstanceId": {i.ID}}, &said); err != nil {
			return out, err
		}
	}
	text, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(said.Output), ""))
	if err != nil {
		return out, protocol.Errorf(protocol.Unavailable, "The console could not be read.")
	}
	lines := strings.Split(strings.TrimRight(string(text), "\r\n"), "\n")
	keep := p.Lines
	if keep <= 0 {
		keep = 200
	}
	out.Text = strings.ToValidUTF8(strings.Join(lines[max(0, len(lines)-keep):], "\n"), "")
	return out, nil
}

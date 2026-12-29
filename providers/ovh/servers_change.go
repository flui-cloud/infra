package ovh

import (
	"context"
	"regexp"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

var reboot = map[string]any{"reboot": map[string]string{"type": "SOFT"}}

type askedState struct {
	Region string `json:"region,omitempty"`
	After  int64  `json:"after,omitempty"`
}

// change asks for something once and waits for a status.
func change[P any](ref func(P) contract.Ref, ask func(ctx context.Context, s *openstack.Session, region, id string, o openstack.Server, p P) error,
	reached func(o openstack.Server, p P) bool, progress string, value func(ctx context.Context, s *openstack.Session, region string, o openstack.Server) (any, error)) protocol.Handler {
	return flow("ask", map[string]action[P, askedState]{
		"ask": func(ctx context.Context, s *openstack.Session, op *steps.Op[P, askedState]) (steps.Next, error) {
			o, region, err := whereIsServer(ctx, s, ref(op.Params))
			if err != nil {
				return steps.Next{}, err
			}
			if region == "" {
				return steps.Next{}, missing("server")
			}
			if err := ask(ctx, s, region, o.ID, o, op.Params); err != nil {
				return steps.Next{}, err
			}
			op.State = askedState{Region: region, After: time.Now().Add(calm).UnixMilli()}
			return steps.Go("wait"), nil
		},
		"wait": func(ctx context.Context, s *openstack.Session, op *steps.Op[P, askedState]) (steps.Next, error) {
			_, id := module.Split(ref(op.Params))
			o, err := s.Server(ctx, op.State.Region, id)
			if err != nil {
				return steps.Next{}, err
			}
			if o.Status == "ERROR" {
				return steps.Next{}, broken(o, op.State.Region)
			}
			if now() < op.State.After || o.TaskState != "" || !reached(o, op.Params) {
				return steps.Wait(pace, patient, progress, tooSlow("The server did not get there in time.")), nil
			}
			v, err := value(ctx, s, op.State.Region, o)
			return steps.Finish(v), err
		},
	})
}

func whole(ctx context.Context, s *openstack.Session, region string, o openstack.Server) (any, error) {
	return describe(ctx, s, region, o)
}

var power = change(func(p contract.PowerParams) contract.Ref { return p.Ref },
	func(ctx context.Context, s *openstack.Session, region, id string, o openstack.Server, p contract.PowerParams) error {
		off := o.Status == "SHUTOFF"
		switch p.To {
		case "on":
			if off {
				return s.Act(ctx, region, id, map[string]any{"os-start": nil}, nil)
			}
		case "off":
			if !off {
				return s.Act(ctx, region, id, map[string]any{"os-stop": nil}, nil)
			}
		case "reboot":
			return s.Act(ctx, region, id, reboot, nil)
		default:
			return protocol.Invalid("to", "A server can be turned on, off or rebooted.")
		}
		return nil
	},
	func(o openstack.Server, p contract.PowerParams) bool {
		if p.To == "off" {
			return o.Status == "SHUTOFF"
		}
		return o.Status == "ACTIVE"
	}, "Waiting for the server", whole)

var debian = regexp.MustCompile(`^Debian 1[2-9]$`)

// enterRescue starts the server from Debian. With no image named, OVHcloud
// uses the server's own, and the server then starts from the very disk it is
// being rescued from.
var enterRescue = change(func(p contract.RefParams) contract.Ref { return p.Ref },
	func(ctx context.Context, s *openstack.Session, region, id string, o openstack.Server, _ contract.RefParams) error {
		if o.Status == "RESCUE" {
			return nil
		}
		image, err := findImage(ctx, s, region, debian)
		if err != nil {
			return err
		}
		if image == nil {
			return protocol.Errorf(protocol.NotSupported, "OVHcloud publishes no Debian image in %s, so this server cannot be rescued from here.", region)
		}
		return s.Act(ctx, region, id, map[string]any{"rescue": map[string]string{"rescue_image_ref": image.ID}}, nil)
	},
	func(o openstack.Server, _ contract.RefParams) bool { return o.Status == "RESCUE" }, "Starting the rescue system",
	func(ctx context.Context, s *openstack.Session, region string, _ openstack.Server) (any, error) {
		out := contract.RescueResult{System: "Debian", InitialUser: "debian"}
		if image, err := findImage(ctx, s, region, debian); err == nil && image != nil {
			out.System = image.Name
		}
		return out, nil
	})

var leaveRescue = change(func(p contract.RefParams) contract.Ref { return p.Ref },
	func(ctx context.Context, s *openstack.Session, region, id string, o openstack.Server, _ contract.RefParams) error {
		if o.Status != "RESCUE" {
			return nil
		}
		return s.Act(ctx, region, id, map[string]any{"unrescue": nil}, nil)
	},
	func(o openstack.Server, _ contract.RefParams) bool { return o.Status == "ACTIVE" }, "Starting the server's own system",
	func(context.Context, *openstack.Session, string, openstack.Server) (any, error) { return nil, nil })

func console(ctx context.Context, c *protocol.Connection, p contract.ConsoleParams) (contract.ConsoleOutput, error) {
	var out contract.ConsoleOutput
	s, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	o, region, err := whereIsServer(ctx, s, p.Ref)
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
	out.Text, err = s.Console(ctx, region, o.ID, lines)
	return out, err
}

func consoleURL(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.ConsoleURL, error) {
	s, err := open(ctx, c)
	if err != nil {
		return contract.ConsoleURL{}, err
	}
	o, region, err := whereIsServer(ctx, s, p.Ref)
	if err != nil {
		return contract.ConsoleURL{}, err
	}
	if region == "" {
		return contract.ConsoleURL{}, missing("server")
	}
	var out struct {
		Console contract.ConsoleURL `json:"console"`
	}
	err = s.Act(ctx, region, o.ID, map[string]any{"os-getVNCConsole": map[string]string{"type": "novnc"}}, &out)
	return out.Console, err
}

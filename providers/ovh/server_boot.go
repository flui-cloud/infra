package ovh

import (
	"context"
	"regexp"
	"slices"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/steps"
)

func now() int64 { return time.Now().UnixMilli() }

// watch reads the console until something in it decides, or time is up. A
// console that cannot be read decides nothing: it never fails a creation.
func watch(ctx context.Context, s *openstack.Session, op *creation, limit time.Duration, progress string, decide func(text string) string, otherwise string) (steps.Next, error) {
	st := &op.State
	if st.Until == 0 {
		st.Until = time.Now().Add(limit).UnixMilli()
	}
	text, err := s.Console(ctx, st.Region, op.Resource(contract.TypeServer, mainRole).ID, 500)
	if err == nil {
		if to := decide(text); to != "" {
			st.Until = 0
			return steps.Go(to), nil
		}
	}
	if now() > st.Until {
		st.Until = 0
		return steps.Go(otherwise), nil
	}
	return steps.Wait(pace, 0, progress, nil), nil
}

// waitBoot holds the private interface back until the system runs. The
// provider says "active" before the machine has powered on, and an interface
// that is there at power-on leaves the server without any address.
func waitBoot(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	return watch(ctx, s, op, bootWait, "Waiting for the system to start", func(text string) string {
		if slices.ContainsFunc(started, func(m *regexp.Regexp) bool { return m.MatchString(text) }) {
			return "attach"
		}
		return ""
	}, "attach")
}

func attachNetworks(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	st := &op.State
	if st.Net >= len(op.Params.Networks) {
		return steps.Go("crash"), nil
	}
	_, network := module.Split(op.Params.Networks[st.Net].Ref)
	wait, err := join(ctx, s, op.Attempt, &st.After, st.Region, op.Resource(contract.TypeServer, mainRole).ID, network)
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	st.Net++
	return steps.Go("attach"), nil
}

// join connects a server to a network once. After a lost answer it gives the
// provider time to show the interface before it asks for another.
func join(ctx context.Context, s *openstack.Session, attempt int, after *int64, region, server, network string) (*steps.Next, error) {
	there, err := s.Interfaces(ctx, region, server)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(there, func(i openstack.Interface) bool { return i.NetID == network }) {
		*after = 0
		return nil, nil
	}
	if attempt > 1 {
		*after = time.Now().Add(settle).UnixMilli()
	}
	if now() < *after {
		w := steps.Wait(min(pace, settle/4), 0, "Checking what the last attempt left", nil)
		return &w, nil
	}
	*after = 0
	return nil, s.AttachInterface(ctx, region, server, network)
}

// watchForCrash restarts the server only when its system says the interface
// was missing. A restart at any other time would stop the installation halfway.
func watchForCrash(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	return watch(ctx, s, op, crashWait, "Checking the private network", func(text string) string {
		switch {
		case lostNIC.MatchString(text):
			return "reboot"
		case calmNIC.MatchString(text):
			return "volumes"
		}
		return ""
	}, "volumes")
}

// noteRestart keeps when the server last changed, so that a restart whose
// answer was lost is recognised and not asked for twice.
func noteRestart(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	o, err := current(ctx, s, op)
	if err != nil {
		return steps.Next{}, err
	}
	if o == nil {
		return steps.Wait(pace, patient, "Waiting for the server", nil), nil
	}
	op.State.Seen = seen(o)
	return steps.Go("restart"), nil
}

func seen(o *openstack.Server) string { return o.Updated.Format(time.RFC3339Nano) }

func restart(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	if op.Attempt > 1 {
		o, err := current(ctx, s, op)
		if err != nil {
			return steps.Next{}, err
		}
		if o != nil && (seen(o) != op.State.Seen || o.Status != "ACTIVE") {
			op.State.After = time.Now().Add(calm).UnixMilli()
			return steps.Go("back"), nil
		}
	}
	if err := s.Reboot(ctx, op.State.Region, op.Resource(contract.TypeServer, mainRole).ID); err != nil {
		return steps.Next{}, err
	}
	op.State.After = time.Now().Add(calm).UnixMilli()
	return steps.Go("back"), nil
}

func waitBack(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	if now() >= op.State.After {
		o, err := current(ctx, s, op)
		if err != nil {
			return steps.Next{}, err
		}
		if o != nil && o.Status == "ACTIVE" {
			op.State.After = 0
			return steps.Go("volumes"), nil
		}
	}
	return steps.Wait(pace, patient, "Waiting for the server to restart", tooSlow("The server did not restart in time.")), nil
}

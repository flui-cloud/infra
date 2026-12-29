package google

import (
	"context"
	"time"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const patient = 15 * time.Minute

// The tests build the module with shorter ones.
var (
	paceText   = "3s"
	settleText = "60s"

	pace   = duration(paceText)
	settle = duration(settleText)
)

func duration(text string) time.Duration {
	d, err := time.ParseDuration(text)
	if err != nil {
		panic(err)
	}
	return d
}

// state is what the operations keep between calls.
type state struct {
	Region string `json:"region,omitempty"`
	Zone   string `json:"zone,omitempty"`
	Subnet string `json:"subnet,omitempty"`
	Image  string `json:"image,omitempty"`
	Disk   string `json:"disk,omitempty"`
	Index  int    `json:"index,omitempty"`
	// Asked are the things already asked to go: from then on, not finding one
	// means it is gone, however recent it is.
	Asked map[string]bool `json:"asked,omitempty"`
	// From is the server an address was taken from.
	From string `json:"from,omitempty"`
	// Pending is the work Google has accepted and not finished, and Doing what
	// it is about.
	Pending []work `json:"pending,omitempty"`
	Doing   string `json:"doing,omitempty"`
}

// work is one operation of Google. It belongs to a zone, to a region or to the
// whole project.
type work struct {
	Name   string `json:"name"`
	Zone   string `json:"zone,omitempty"`
	Region string `json:"region,omitempty"`
	// Makes is what appears once it is finished, and never if it fails.
	Makes contract.ResourceType `json:"makes,omitempty"`
	ID    string                `json:"id,omitempty"`
}

// begun writes down work Google has just accepted.
func (s *state) begun(o *compute.Operation, err error) error {
	if err != nil {
		return said(err)
	}
	if o == nil || o.Name == "" {
		return protocol.Errorf(protocol.Unavailable, "Google Cloud did not say what it is doing.")
	}
	s.Pending = append(s.Pending, work{Name: o.Name, Zone: last(o.Zone), Region: last(o.Region)})
	return nil
}

func (a account) operation(ctx context.Context, w work) (*compute.Operation, error) {
	var o *compute.Operation
	var err error
	switch {
	case w.Zone != "":
		o, err = a.ZoneOperations.Get(a.project, w.Zone, w.Name).Context(ctx).Do()
	case w.Region != "":
		o, err = a.RegionOperations.Get(a.project, w.Region, w.Name).Context(ctx).Do()
	default:
		o, err = a.GlobalOperations.Get(a.project, w.Name).Context(ctx).Do()
	}
	return o, said(err)
}

// refusal is why finished work went wrong, or nothing when it went well.
func refusal(o *compute.Operation) *protocol.Error {
	if o.Error == nil || len(o.Error.Errors) == 0 {
		return nil
	}
	return worded(int(o.HttpErrorStatusCode), o.Error.Errors[0].Code, o.Error.Errors[0].Message)
}

// pending waits for the work of the steps before. Google accepts almost
// everything, and says only here that there is no room or that a limit was
// reached.
func (a account) pending(ctx context.Context, s *state, forget func(contract.ResourceType, string)) (*steps.Next, error) {
	left, again := []work{}, false
	for _, w := range s.Pending {
		o, err := a.operation(ctx, w)
		if protocol.Is(err, protocol.NotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if o.Status != "DONE" {
			left = append(left, w)
			continue
		}
		refused := refusal(o)
		if refused == nil {
			continue
		}
		if !passing(refused, w) {
			return nil, refused
		}
		// The step asks again. Reading the same work again would only say the
		// same.
		if w.Makes != "" {
			forget(w.Makes, w.ID)
		}
		delete(s.Asked, rebooted)
		again = true
	}
	if s.Pending = left; len(left) == 0 && !again {
		return nil, nil
	}
	return new(waiting(s.Doing)), nil
}

// passing says whether work that failed may go well another time. Something in
// use gets free when it is there to be deleted, not when it is there to be
// used.
func passing(refused *protocol.Error, w work) bool {
	switch code(refused) {
	case notReady:
		return true
	case inUse, alsoInUse:
		return w.Makes == ""
	}
	return refused.Code == protocol.Unavailable || refused.Code == protocol.RateLimited
}

type action[P any] func(ctx context.Context, a account, op *steps.Op[P, state]) (steps.Next, error)

// one is an operation of a single step, called until it is done.
func one[P any](do action[P]) protocol.Handler { return flow("do", map[string]action[P]{"do": do}) }

func flow[P any](first string, all map[string]action[P]) protocol.Handler {
	named := make(map[string]steps.Step[P, state], len(all))
	for name, do := range all {
		named[name] = func(ctx context.Context, op *steps.Op[P, state]) (steps.Next, error) {
			a, err := open(op.Connection)
			if err != nil {
				return steps.Next{}, err
			}
			if wait, err := a.pending(ctx, &op.State, op.Forget); wait != nil || err != nil {
				return steps.OrWait(wait), err
			}
			next, err := do(ctx, a, op)
			if code(err) == notReady {
				return waiting("Waiting for Google Cloud to finish something else"), nil
			}
			return next, err
		}
	}
	return steps.Flow[P, state]{Version: version, Format: 1, First: first, Steps: named}.Handle
}

func waiting(doing string) steps.Next {
	return steps.Wait(pace, patient, doing, protocol.Errorf(protocol.Unavailable, "Google Cloud took too long. The last step was: %s.", doing))
}

// working waits for what was just asked.
func working[P any](op *steps.Op[P, state], doing string) steps.Next {
	op.State.Doing = doing
	return waiting(doing)
}

// early turns "not found" into a wait while something new may not be shown
// yet.
func early[P any](op *steps.Op[P, state], next steps.Next, err error, made ...*contract.Resource) (steps.Next, error) {
	if protocol.Is(err, protocol.NotFound) {
		for _, r := range made {
			if r != nil && op.Young(r, settle) {
				return waiting("Waiting for Google Cloud to show what was made"), nil
			}
		}
	}
	return next, err
}

// making is one thing to make. Google keeps a name to one thing only, so
// asking twice never makes two.
type making struct {
	kind        contract.ResourceType
	role, title string
	// name is the title the way Google takes it, and place its region.
	name, place string
	doing       string
	get         func(ctx context.Context) (thing, error)
	ask         func(ctx context.Context) (*compute.Operation, error)
}

func (m making) find(ctx context.Context, want contract.Labels) (*contract.Resource, error) {
	t, err := m.get(ctx)
	if protocol.Is(err, protocol.NotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !t.carries(want) {
		return nil, protocol.Errorf(protocol.Conflict, "Something named %q is already there at Google Cloud.", m.name)
	}
	return t.resource(), nil
}

// make asks for one thing and goes on, or answers what to wait for.
func create[P any](ctx context.Context, op *steps.Op[P, state], m making) (*steps.Next, error) {
	_, wait, err := op.Create(ctx, steps.Creation{Type: m.kind, Role: m.role, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) { return m.find(ctx, mine(op, m.role)) },
		Create: func(ctx context.Context) (*contract.Resource, error) {
			o, err := m.ask(ctx)
			if err := op.State.begun(o, err); err != nil {
				return nil, err
			}
			if o.TargetId == 0 {
				return nil, protocol.Errorf(protocol.Unavailable, "Google Cloud did not say what it is making.")
			}
			op.State.Doing = m.doing
			w := &op.State.Pending[len(op.State.Pending)-1]
			w.Makes, w.ID = m.kind, digits(o.TargetId)
			return &contract.Resource{Ref: contract.Ref{ID: digits(o.TargetId), Location: m.place}, Name: m.title}, nil
		}})
	if c := code(err); c == alreadyThere || c == alsoThere {
		// Another try got there first, and the next round will see it.
		return new(waiting(m.doing)), nil
	}
	if wait == nil && err == nil && len(op.State.Pending) > 0 {
		// Still in this step, so that it can ask again if the work fails.
		return new(waiting(m.doing)), nil
	}
	return wait, err
}

// mine are the labels that find what this operation made in a role.
func mine[P any](op *steps.Op[P, state], role string) contract.Labels {
	return contract.Labels{contract.LabelInstallation: op.Installation, contract.LabelKey: op.Key, contract.LabelRole: role}
}

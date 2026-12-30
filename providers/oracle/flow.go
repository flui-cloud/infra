package oracle

import (
	"context"
	"errors"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	patient = 10 * time.Minute
	// shutting is longer than the quarter of an hour a system has to shut down
	// by itself. Oracle refuses to force one that is already doing it.
	shutting = 16 * time.Minute
)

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
	// Zones are the ones left to try when the first has no room.
	Zones  []string `json:"zones,omitempty"`
	Subnet string   `json:"subnet,omitempty"`
	Image  string   `json:"image,omitempty"`
	Index  int      `json:"index,omitempty"`
	// Nonce makes the tokens of this run its own: Oracle keeps one for a day,
	// and would answer with what was deleted since.
	Nonce string `json:"nonce,omitempty"`
	// Asked are the things already asked to go or to change.
	Asked map[string]bool `json:"asked,omitempty"`
	// From is the server an address was taken from.
	From string `json:"from,omitempty"`
	// Unsure counts the deletions answered with "not there, or not for you" for
	// something that is there.
	Unsure int `json:"unsure,omitempty"`
	// After is when a server asked to reboot can be looked at again.
	After int64 `json:"after,omitempty"`
}

func (s *state) ask(what string) {
	if s.Asked == nil {
		s.Asked = map[string]bool{}
	}
	s.Asked[what] = true
}

// token is the same for every try to make one thing, so that Oracle makes it
// once even when its answer got lost.
func token[P any](op *steps.Op[P, state], role string) *string {
	return new("flui-" + hash(op.Installation+"\n"+op.Key+"\n"+role+"\n"+op.State.Zone+"\n"+op.State.Nonce, 40))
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
			next, err := do(ctx, a, op)
			if wait := notNow(err); wait != nil {
				return *wait, nil
			}
			if errors.Is(err, unsure) {
				if op.State.Unsure++; op.State.Unsure > 3 {
					return steps.Next{}, protocol.Errorf(protocol.PermissionDenied, noPolicy).From(hiddenOrGone, "")
				}
				return waiting("Checking what is left"), nil
			}
			return next, err
		}
	}
	return steps.Flow[P, state]{Version: version, Format: 1, First: first, Steps: named}.Handle
}

// creating is a flow that makes something. What its tokens are drawn from is
// decided a call before the first of them is used: a call whose answer gets
// lost leaves nothing behind to draw the same one from.
func creating[P any](first string, all map[string]action[P]) protocol.Handler {
	all["begin"] = func(_ context.Context, _ account, op *steps.Op[P, state]) (steps.Next, error) {
		op.State.Nonce = time.Now().UTC().Format(time.RFC3339Nano)
		return steps.Go(first), nil
	}
	return flow("begin", all)
}

func waiting(doing string) steps.Next { return within(patient, doing) }

func within(limit time.Duration, doing string) steps.Next {
	return steps.Wait(pace, limit, doing, protocol.Errorf(protocol.Unavailable, "Oracle Cloud took too long. The last step was: %s.", doing))
}

// notNow is the wait for a refusal that passes by itself.
func notNow(err error) *steps.Next {
	switch {
	case code(err) == wrongState:
		return new(waiting("Waiting for Oracle Cloud to finish something else"))
	case protocol.Is(err, protocol.RateLimited):
		return new(steps.Wait(3*pace, patient, "Waiting for Oracle Cloud to accept more requests", refusedTooLong))
	}
	return nil
}

// refusedTooLong ends a wait that is part of the work: a server turned on or
// off twice in a row is refused for more than a minute, and nothing says how
// long.
var refusedTooLong = protocol.Errorf(protocol.RateLimited, "Oracle Cloud went on refusing requests from this account. Try again later.")

// early turns "not found" into a wait while something new may not be shown
// yet.
func early[P any](op *steps.Op[P, state], next steps.Next, err error, made ...*contract.Resource) (steps.Next, error) {
	if protocol.Is(err, protocol.NotFound) {
		for _, r := range made {
			if r != nil && op.Young(r, settle) {
				return waiting("Waiting for Oracle Cloud to show what was made"), nil
			}
		}
	}
	return next, err
}

// making is one thing to make.
type making struct {
	kind contract.ResourceType
	role string
	// name is refused when something else has it, unless it is empty: Oracle
	// itself lets two things have the same.
	name string
	list func(ctx context.Context) ([]thing, error)
	ask  func(ctx context.Context, tags map[string]string) (thing, error)
	more contract.Labels
}

func (m making) find(ctx context.Context, want contract.Labels) (*contract.Resource, error) {
	all, err := m.list(ctx)
	if err != nil {
		return nil, err
	}
	taken := false
	for _, t := range all {
		if t.leaving {
			continue
		}
		if t.carries(want) {
			return t.resource(), nil
		}
		taken = taken || m.name != "" && t.name == m.name
	}
	if taken {
		return nil, protocol.Errorf(protocol.Conflict, "Something named %q is already there at Oracle Cloud.", m.name)
	}
	return nil, nil
}

func create[P any](ctx context.Context, op *steps.Op[P, state], m making) (*contract.Resource, *steps.Next, error) {
	return op.Create(ctx, steps.Creation{Type: m.kind, Role: m.role, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) { return m.find(ctx, mine(op, m.role)) },
		Create: func(ctx context.Context) (*contract.Resource, error) {
			marks, err := module.Tags(op.Labels(m.role, m.more))
			if err != nil {
				return nil, err
			}
			t, err := m.ask(ctx, marks)
			if err = said(err); err != nil {
				return nil, err
			}
			if t.id == "" {
				return nil, protocol.Errorf(protocol.Unavailable, "Oracle Cloud did not say what it made.")
			}
			return t.resource(), nil
		}})
}

// mine are the labels that find what this operation made in a role.
func mine[P any](op *steps.Op[P, state], role string) contract.Labels {
	return contract.Labels{contract.LabelInstallation: op.Installation, contract.LabelKey: op.Key, contract.LabelRole: role}
}

// things reads a list as what Flui knows of each.
func things[T any](list func(ctx context.Context) ([]T, error), convert func(T) thing) func(ctx context.Context) ([]thing, error) {
	return func(ctx context.Context) ([]thing, error) {
		all, err := list(ctx)
		out := make([]thing, 0, len(all))
		for _, one := range all {
			out = append(out, convert(one))
		}
		return out, err
	}
}

// unsure is the answer to a deletion that means two things: it went a moment
// ago, or this user may not delete it. The next round tells.
var unsure = errors.New("not there, or not for this user")

// going is a request to delete. What something else still uses is asked again
// on the next round.
func going(err error) error {
	switch err = said(err); {
	case protocol.Is(err, protocol.Conflict) && code(err) != "":
		return nil
	case protocol.Is(err, protocol.NotFound):
		return unsure
	}
	return err
}

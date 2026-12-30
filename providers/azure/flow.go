package azure

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	patient = 10 * time.Minute
	// unheard is longer than Azure waits for a system that missed the request
	// to stop. It then goes on by itself, and cannot be hurried.
	unheard = 14 * time.Minute
)

// The tests build the module with shorter ones.
var (
	paceText    = "3s"
	settleText  = "20s"
	bootingText = "60s"

	pace   = duration(paceText)
	settle = duration(settleText)
	// booting is how long the system of a server takes to come up. One asked to
	// stop before that can miss it, and Azure then waits ten minutes for it.
	booting = duration(bootingText)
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
	Wall   string `json:"wall,omitempty"`
	ARM    bool   `json:"arm,omitempty"`
	Index  int    `json:"index,omitempty"`
	// Mark goes with the name of what is made here: Azure knows a thing by its
	// name only, and another can have it later.
	Mark string `json:"mark,omitempty"`
	// Asked are the things already asked to go or to change.
	Asked map[string]bool `json:"asked,omitempty"`
	// After is when a server asked to reboot can be looked at again.
	After int64 `json:"after,omitempty"`
}

func (s *state) ask(what string) {
	if s.Asked == nil {
		s.Asked = map[string]bool{}
	}
	s.Asked[what] = true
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
			if has(busy, code(err)) {
				return waiting("Waiting for Azure to finish something else"), nil
			}
			return next, err
		}
	}
	return steps.Flow[P, state]{Version: version, Format: 1, First: first, Steps: named}.Handle
}

// creating is a flow that makes something. The mark is chosen a call before it
// is used: a call whose answer gets lost would choose another.
func creating[P any](first string, all map[string]action[P]) protocol.Handler {
	all["begin"] = func(_ context.Context, _ account, op *steps.Op[P, state]) (steps.Next, error) {
		mark := make([]byte, 4)
		_, _ = rand.Read(mark)
		op.State.Mark = hex.EncodeToString(mark)
		return steps.Go(first), nil
	}
	return flow("begin", all)
}

func waiting(doing string) steps.Next { return upTo(patient, doing) }

func upTo(limit time.Duration, doing string) steps.Next {
	return steps.Wait(pace, limit, doing, protocol.Errorf(protocol.Unavailable, "Azure took too long. The last step was: %s.", doing))
}

// making is one thing to make. Azure keeps a name to one thing only, so asking
// twice never makes two.
type making struct {
	kind contract.ResourceType
	role string
	// title is what Flui calls it, name what Azure does, and place its region.
	title, name, place, doing string
	more                      contract.Labels
	// server is, on what goes away with a server, that server.
	server string
	get    func(ctx context.Context) (thing, error)
	ask    func(ctx context.Context, tags map[string]*string) error
	// why says what went wrong with something that was accepted.
	why func(ctx context.Context) error
}

// find answers what this operation already made, and refuses a name that
// something else has: asked for again, Azure would change that instead.
func (m making) find(ctx context.Context, want contract.Labels) (*thing, error) {
	t, err := m.get(ctx)
	if protocol.Is(err, protocol.NotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !t.carries(want) || m.server != "" && t.server != m.server {
		return nil, protocol.Errorf(protocol.Conflict, "Something named %q is already there in Azure.", m.name)
	}
	return &t, nil
}

func (m making) tags(labels contract.Labels, mark string) (map[string]*string, error) {
	plain, err := module.Tags(labels)
	if err != nil {
		return nil, err
	}
	plain[markTag], plain[nameTag] = mark, m.title
	if m.server != "" {
		plain[serverTag] = m.server
	}
	return pointed(plain), nil
}

// create asks for one thing and goes on once Azure is done with it, or answers
// what to wait for.
func create[P any](ctx context.Context, op *steps.Op[P, state], m making) (*thing, *steps.Next, error) {
	made, wait, err := op.Create(ctx, steps.Creation{Type: m.kind, Role: m.role, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			t, err := m.find(ctx, mine(op, m.role))
			if t == nil || err != nil {
				return nil, err
			}
			return t.resource(), nil
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			tags, err := m.tags(op.Labels(m.role, m.more), op.State.Mark)
			if err != nil {
				return nil, err
			}
			if err := said(m.ask(ctx, tags)); err != nil {
				return nil, err
			}
			return &contract.Resource{Ref: contract.Ref{ID: marked(m.name, op.State.Mark), Location: m.place}, Name: m.title}, nil
		}})
	if wait != nil || err != nil {
		return nil, wait, err
	}
	t, err := m.get(ctx)
	if protocol.Is(err, protocol.NotFound) {
		if op.Young(made, settle) {
			return nil, new(waiting(m.doing)), nil
		}
		return nil, nil, protocol.Errorf(protocol.Unavailable, "%s went away while it was being made.", m.title)
	}
	if err != nil {
		return nil, nil, err
	}
	switch t.state {
	case succeeded:
		return &t, nil, nil
	case failed, "Canceled":
		return nil, nil, m.unmade(ctx)
	}
	return nil, new(waiting(m.doing)), nil
}

func (m making) unmade(ctx context.Context) error {
	if m.why != nil {
		if err := m.why(ctx); err != nil {
			return err
		}
	}
	return protocol.Errorf(protocol.InvalidRequest, "Azure could not finish making %s. Delete it and try again.", m.title)
}

// mine are the labels that find what this operation made in a role.
func mine[P any](op *steps.Op[P, state], role string) contract.Labels {
	return contract.Labels{contract.LabelInstallation: op.Installation, contract.LabelKey: op.Key, contract.LabelRole: role}
}

var used = regexp.MustCompile(`(?i)InUse|CannotBeDeleted|AttachedToVM|OperationNotAllowed`)

// going is a request to delete. What is already gone is fine, and what
// something else still uses is asked again on the next round. Anything else,
// like a lock somebody put on it, is for a person.
func going(err error) error {
	if err = said(err); has(busy, code(err)) || used.MatchString(code(err)) {
		return nil
	}
	return module.Gone(err)
}

func foreign(id string) error {
	name, _, _ := strings.Cut(id, ":")
	return protocol.Errorf(protocol.InvalidRequest, "%s does not belong to this installation of Flui.", name)
}

package proxmox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	patient = 10 * time.Minute
	// downloading is for the image of the system, over the line of a home.
	downloading = 30 * time.Minute
)

// The tests build the module with shorter ones.
var (
	paceText    = "3s"
	settleText  = "20s"
	bootingText = "30s"

	pace   = duration(paceText)
	settle = duration(settleText)
	// booting is how long the system of a server may take to come up. Before
	// that it does not hear that it has to shut down.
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
	Mark string `json:"mark,omitempty"`
	Node string `json:"node,omitempty"`
	// Task is the one to wait for before going on.
	Task string `json:"task,omitempty"`
	// Tasks is the same for each of many servers.
	Tasks   map[string]string `json:"tasks,omitempty"`
	Storage string            `json:"storage,omitempty"`
	Images  string            `json:"images,omitempty"`
	Bridge  string            `json:"bridge,omitempty"`
	// Since is when the operation began.
	Since int64           `json:"since,omitempty"`
	Asked map[string]bool `json:"asked,omitempty"`
}

func (s *state) ask(what string) {
	if s.Asked == nil {
		s.Asked = map[string]bool{}
	}
	s.Asked[what] = true
}

type action[P any] func(ctx context.Context, a account, op *steps.Op[P, state]) (steps.Next, error)

func flow[P any](first string, all map[string]action[P]) protocol.Handler {
	named := make(map[string]steps.Step[P, state], len(all)+1)
	for name, do := range all {
		named[name] = func(ctx context.Context, op *steps.Op[P, state]) (steps.Next, error) {
			a, err := open(op.Connection)
			if err != nil {
				return steps.Next{}, err
			}
			next, err := do(ctx, a, op)
			if says(err, busy) {
				return waiting("Waiting for Proxmox to finish something else"), nil
			}
			return next, err
		}
	}
	named["begin"] = func(_ context.Context, op *steps.Op[P, state]) (steps.Next, error) {
		mark := make([]byte, 4)
		_, _ = rand.Read(mark)
		op.State.Mark, op.State.Since = hex.EncodeToString(mark), time.Now().UnixMilli()
		return steps.Go(first), nil
	}
	return steps.Flow[P, state]{Version: version, Format: 1, First: "begin", Steps: named}.Handle
}

func waiting(doing string) steps.Next { return within(patient, doing) }

func within(limit time.Duration, doing string) steps.Next {
	return steps.Wait(pace, limit, doing, protocol.Errorf(protocol.Unavailable, "Proxmox took too long. The last step was: %s.", doing))
}

// quiet is whether nothing is going on that this operation asked for. An answer
// that got lost leaves a task nobody knows of, so those on the same server or of
// the same sort count too.
func quiet[P any](ctx context.Context, a account, op *steps.Op[P, state], node string, only url.Values) (bool, error) {
	if op.State.Task != "" {
		over, err := a.ended(ctx, node, op.State.Task)
		if over {
			op.State.Task = ""
		}
		if err != nil || !over {
			return false, err
		}
	}
	n, err := a.running(ctx, node, only)
	return err == nil && n == 0, err
}

// calm is the same for one server, which can also be locked by somebody else.
func calm[P any](ctx context.Context, a account, op *steps.Op[P, state], s server) (bool, error) {
	if s.Lock != "" || s.config["lock"] != "" {
		return false, nil
	}
	return quiet(ctx, a, op, s.Node, url.Values{"vmid": {text(s.Number)}})
}

// asking is a change that goes on after its answer.
func asking[P any](ctx context.Context, a account, op *steps.Op[P, state], method, path string, form url.Values, doing string) (steps.Next, error) {
	upid, err := a.change(ctx, method, path, form)
	if err != nil {
		return steps.Next{}, err
	}
	op.State.Task = upid
	return waiting(doing), nil
}

func foreign(id string) error {
	number, _, _ := strings.Cut(id, ":")
	return protocol.Errorf(protocol.InvalidRequest, "The server %s does not belong to this installation of Flui.", number)
}

// mine are the labels that find what this operation made.
func mine[P any](op *steps.Op[P, state]) contract.Labels {
	return contract.Labels{contract.LabelInstallation: op.Installation, contract.LabelKey: op.Key}
}

func text(n int) string { return strconv.Itoa(n) }

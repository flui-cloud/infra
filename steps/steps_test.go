package steps

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

type params struct{}
type state struct{ Seen int }

type world struct {
	now     time.Time
	made    []contract.Resource
	visible bool
	creates int
	err     error
}

func (w *world) flow() Flow[params, state] {
	return Flow[params, state]{
		Version: "1.0.0", Format: 2, First: "make", Now: func() time.Time { return w.now },
		Read: func(format int, data json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"at":"ready","state":{"Seen":41}}`), nil
		},
		Steps: map[string]Step[params, state]{
			"make": func(ctx context.Context, op *Op[params, state]) (Next, error) {
				_, wait, err := op.Create(ctx, Creation{
					Type: contract.TypeServer, Role: "main", Settle: 10 * time.Second,
					Find: func(context.Context) (*contract.Resource, error) {
						if w.visible && len(w.made) > 0 {
							r := w.made[0]
							return &r, nil
						}
						return nil, nil
					},
					Create: func(context.Context) (*contract.Resource, error) {
						if w.err != nil {
							return nil, w.err
						}
						w.creates++
						w.made = append(w.made, server("s-1"))
						r := w.made[len(w.made)-1]
						return &r, nil
					},
				})
				if err != nil {
					return Next{}, err
				}
				if wait != nil {
					return *wait, nil
				}
				return Go("ready"), nil
			},
			"ready": func(_ context.Context, op *Op[params, state]) (Next, error) {
				op.State.Seen++
				if op.State.Seen > 40 {
					return Finish(op.State.Seen), nil
				}
				return Wait(time.Second, time.Minute, "Starting", protocol.Errorf(protocol.Capacity, "Too slow.")), nil
			},
		},
	}
}

func (w *world) call(t *testing.T, attempt int, last *Result) (*Result, error) {
	t.Helper()
	o := &protocol.Operation{Key: "node-1", Installation: "here", Step: 1, Attempt: attempt}
	if last != nil {
		o.Resources, _ = json.Marshal(last.Resources)
		if last.Bookmark != nil {
			o.Bookmark, _ = json.Marshal(last.Bookmark)
		}
	}
	out, err := w.flow().Handle(context.Background(), &protocol.Request{Params: json.RawMessage(`{}`), Operation: o})
	if err != nil {
		return nil, err
	}
	r := out.(Result)
	return &r, nil
}

func must(t *testing.T, r *Result, err error) *Result {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func code(err error) protocol.Code {
	var e *protocol.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func server(id string) contract.Resource {
	var r contract.Resource
	r.ID = id
	return r
}

func start() *world { return &world{now: time.Unix(1_800_000_000, 0)} }

func TestSecondAttemptWaitsBeforeCreating(t *testing.T) {
	w := start()
	w.made = []contract.Resource{server("s-0")}
	r, err := w.call(t, 2, nil)
	must(t, r, err)
	if r.State != contract.Running || r.RetryAfterMs == 0 || w.creates != 0 {
		t.Fatalf("created too early: %+v", r)
	}
	w.visible = true
	r, err = w.call(t, 1, r)
	must(t, r, err)
	if w.creates != 0 || len(r.Resources) != 1 || r.Resources[0].ID != "s-0" {
		t.Fatalf("did not take what was there: %+v", r)
	}
}

func TestSecondAttemptCreatesOnceSettled(t *testing.T) {
	w := start()
	r, err := w.call(t, 2, nil)
	must(t, r, err)
	w.now = w.now.Add(11 * time.Second)
	r, err = w.call(t, 1, r)
	must(t, r, err)
	if w.creates != 1 || len(r.Resources) != 1 {
		t.Fatalf("creates %d, %+v", w.creates, r)
	}
}

func TestWaitEndsAtItsLimit(t *testing.T) {
	w := start()
	r, err := w.call(t, 1, nil)
	must(t, r, err)
	r, err = w.call(t, 1, r)
	must(t, r, err)
	if r.State != contract.Running || r.Progress != "Starting" {
		t.Fatalf("%+v", r)
	}
	w.now = w.now.Add(61 * time.Second)
	r, err = w.call(t, 1, r)
	must(t, r, err)
	if r.State != contract.Failed || r.Error.Message != "Too slow." || len(r.Resources) != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestALongWaitSaysSo(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	f := Flow[params, state]{Version: "1.0.0", Format: 1, First: "wait", Now: func() time.Time { return now },
		Steps: map[string]Step[params, state]{"wait": func(context.Context, *Op[params, state]) (Next, error) {
			return Wait(time.Second, 10*time.Minute, "Starting", nil), nil
		}}}
	req := &protocol.Request{Params: json.RawMessage(`{}`), Operation: &protocol.Operation{Key: "k", Installation: "i", Attempt: 1}}
	for _, want := range []string{"Starting", "Starting, which is taking longer than usual"} {
		out, err := f.Handle(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		r := out.(Result)
		if r.Progress != want {
			t.Fatalf("%q", r.Progress)
		}
		req.Operation.Bookmark, _ = json.Marshal(r.Bookmark)
		now = now.Add(3 * time.Minute)
	}
}

func TestErrors(t *testing.T) {
	for _, c := range []protocol.Code{protocol.Timeout, protocol.Unavailable, protocol.RateLimited} {
		w := start()
		w.err = protocol.Errorf(c, "Later.")
		if _, err := w.call(t, 1, nil); code(err) != c {
			t.Errorf("%s ended the operation", c)
		}
	}
	for _, c := range []protocol.Code{protocol.Capacity, protocol.Quota, protocol.InvalidCredentials, protocol.Conflict} {
		w := start()
		w.err = protocol.Errorf(c, "No.")
		r, err := w.call(t, 1, nil)
		if err != nil || r.State != contract.Failed || r.Error.Code != c {
			t.Errorf("%s did not end the operation: %+v %v", c, r, err)
		}
	}
}

func TestBookmarks(t *testing.T) {
	w := start()
	older := &Result{Bookmark: &Bookmark{By: "0.9.0", Format: 1, Data: json.RawMessage(`{}`)}}
	r, err := w.call(t, 1, older)
	must(t, r, err)
	if r.State != contract.Done || r.Value != 42 {
		t.Fatalf("an older bookmark was not read: %+v", r)
	}
	newer := &Result{Bookmark: &Bookmark{By: "2.0.0", Format: 3, Data: json.RawMessage(`{}`)}}
	if _, err := w.call(t, 1, newer); code(err) != protocol.NewerBookmark {
		t.Fatalf("a newer bookmark was read: %v", err)
	}
	unknown := &Result{Bookmark: &Bookmark{By: "1.0.0", Format: 2, Data: json.RawMessage(`{"at":"gone"}`)}}
	if _, err := w.call(t, 1, unknown); code(err) != protocol.Internal {
		t.Fatalf("an unknown step ran: %v", err)
	}
}

func TestYoung(t *testing.T) {
	w := start()
	op := &Op[params, state]{now: func() time.Time { return w.now }}
	r := &contract.Resource{CreatedAt: w.now.Add(-5 * time.Second)}
	if !op.Young(r, 10*time.Second) || op.Young(r, 5*time.Second) || op.Young(&contract.Resource{}, time.Hour) {
		t.Fatal("wrong age")
	}
}

// two makes its server in the second step, as real providers do.
func two(w *world, find func() *contract.Resource, after error) Flow[params, state] {
	return Flow[params, state]{Version: "1.0.0", Format: 1, First: "look", Now: func() time.Time { return w.now },
		Steps: map[string]Step[params, state]{
			"look": func(context.Context, *Op[params, state]) (Next, error) { return Go("make"), nil },
			"make": func(ctx context.Context, op *Op[params, state]) (Next, error) {
				_, wait, err := op.Create(ctx, Creation{Type: contract.TypeServer, Role: "main", Settle: 10 * time.Second,
					Find: func(context.Context) (*contract.Resource, error) { return find(), nil },
					Create: func(context.Context) (*contract.Resource, error) {
						w.creates++
						r := server("new")
						r.CreatedAt = w.now.Add(-time.Hour)
						return &r, nil
					}})
				if wait != nil || err != nil {
					return *wait, err
				}
				if after != nil && w.creates == 1 {
					w.creates++
					return Next{}, after
				}
				return Finish(nil), nil
			},
			"idle": func(context.Context, *Op[params, state]) (Next, error) { return Next{}, nil },
		}}
}

func handle(t *testing.T, f Flow[params, state], attempt int, last *Result) *Result {
	t.Helper()
	o := &protocol.Operation{Key: "node-1", Installation: "here", Step: 1, Attempt: attempt}
	if last != nil {
		o.Resources, _ = json.Marshal(last.Resources)
		if last.Bookmark != nil {
			o.Bookmark, _ = json.Marshal(last.Bookmark)
		}
	}
	out, err := f.Handle(context.Background(), &protocol.Request{Params: json.RawMessage(`{}`), Operation: o})
	if err != nil {
		t.Fatal(err)
	}
	r := out.(Result)
	return &r
}

func nothing() *contract.Resource { return nil }

func TestStartingOverChecksWhatWasMade(t *testing.T) {
	w := start()
	old := server("old")
	old.Type, old.Role, old.CreatedAt = contract.TypeServer, "main", w.now.Add(-time.Hour)
	f := two(w, nothing, nil)
	r := handle(t, f, 1, handle(t, f, 2, &Result{Resources: []contract.Resource{old}}))
	if r.State != contract.Running || w.creates != 0 || len(r.Resources) != 0 {
		t.Fatalf("a deleted server was kept, or another made at once: %+v", r)
	}
	w.now = w.now.Add(11 * time.Second)
	r = handle(t, f, 1, r)
	if r.State != contract.Done || w.creates != 1 || r.Resources[0].ID != "new" {
		t.Fatalf("it was not made again: %+v", r)
	}

	w = start()
	f = two(w, func() *contract.Resource { r := old; return &r }, nil)
	r = handle(t, f, 1, handle(t, f, 2, &Result{Resources: []contract.Resource{old}}))
	if r.State != contract.Done || w.creates != 0 {
		t.Fatalf("a server still there was not kept: %+v", r)
	}
}

func TestWhatWasMadeSurvivesAnError(t *testing.T) {
	for _, after := range []error{protocol.Errorf(protocol.Timeout, "Late."), errors.New("a defect")} {
		w := start()
		f := two(w, nothing, after)
		r := handle(t, f, 1, handle(t, f, 1, nil))
		if r.State != contract.Running || len(r.Resources) != 1 || r.RetryAfterMs == 0 {
			t.Fatalf("%v lost the server: %+v", after, r)
		}
		if made := r.Resources[0].CreatedAt; !made.Equal(w.now) {
			t.Fatalf("its age is by the provider's clock: %s", made)
		}
	}
}

func TestAStepHasToDecide(t *testing.T) {
	f := two(start(), nothing, nil)
	f.First = "idle"
	_, err := f.Handle(context.Background(), &protocol.Request{Params: json.RawMessage(`{}`),
		Operation: &protocol.Operation{Key: "k", Installation: "here", Attempt: 1}})
	if code(err) != protocol.Internal {
		t.Fatalf("%v", err)
	}
}

// One lost answer makes the step it hit look twice. The steps after it are
// sure of themselves again.
func TestALostAnswerDoesNotSlowTheStepsAfterIt(t *testing.T) {
	made := []string{}
	step := func(role, next string) Step[params, state] {
		return func(ctx context.Context, op *Op[params, state]) (Next, error) {
			_, wait, err := op.Create(ctx, Creation{Type: contract.TypeServer, Role: role, Settle: time.Hour,
				Find: func(context.Context) (*contract.Resource, error) {
					if role == "first" && len(made) > 0 {
						r := server("s-first")
						return &r, nil
					}
					return nil, nil
				},
				Create: func(context.Context) (*contract.Resource, error) {
					made = append(made, role)
					r := server("s-" + role)
					return &r, nil
				}})
			if err != nil || wait != nil {
				return OrWait(wait), err
			}
			if next == "" {
				return Finish(nil), nil
			}
			return Go(next), nil
		}
	}
	f := Flow[params, state]{Version: "1.0.0", Format: 1, First: "start", Steps: map[string]Step[params, state]{
		"start":  func(context.Context, *Op[params, state]) (Next, error) { return Go("first"), nil },
		"first":  step("first", "second"),
		"second": step("second", ""),
	}}
	o := &protocol.Operation{Key: "k", Installation: "i", Step: 1, Attempt: 1}
	call := func() Result {
		t.Helper()
		out, err := f.Handle(context.Background(), &protocol.Request{Params: json.RawMessage(`{}`), Operation: o})
		if err != nil {
			t.Fatal(err)
		}
		return out.(Result)
	}
	keep := func(r Result) {
		o.Bookmark, _ = json.Marshal(r.Bookmark)
		o.Resources, _ = json.Marshal(r.Resources)
		o.Step, o.Attempt = o.Step+1, 1
	}
	keep(call())
	call()
	o.Attempt = 2
	keep(call())
	if r := call(); r.State != contract.Done || len(made) != 2 {
		t.Fatalf("%s %q after making %v", r.State, r.Progress, made)
	}
}

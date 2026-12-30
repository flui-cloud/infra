// Package steps runs an operation that takes longer than one request. Flui
// calls again until it ends, and keeps between calls everything needed to pick
// it up in another process.
package steps

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// Result is what one call of a stepped operation answers.
type Result struct {
	State        contract.OperationState `json:"state"`
	Bookmark     *Bookmark               `json:"bookmark,omitempty"`
	Resources    []contract.Resource     `json:"resources"`
	RetryAfterMs int64                   `json:"retryAfterMs,omitempty"`
	Progress     string                  `json:"progress,omitempty"`
	Value        any                     `json:"value,omitempty"`
	Error        *protocol.Error         `json:"error,omitempty"`
}

// Bookmark says where an operation stands. A module reads its own format and
// the ones before it.
type Bookmark struct {
	By     string          `json:"by"`
	Format int             `json:"format"`
	Data   json.RawMessage `json:"data"`
}

type position[S any] struct {
	At          string `json:"at"`
	WaitingFrom int64  `json:"waitingFrom,omitempty"`
	SettleUntil int64  `json:"settleUntil,omitempty"`
	// Again marks an operation that started over: what an earlier run left may
	// be there, gone, or not shown yet.
	Again bool `json:"again,omitempty"`
	State S    `json:"state"`
}

// Op is one operation as a step sees it.
type Op[P, S any] struct {
	Key          string
	Installation string
	Attempt      int
	Params       P
	Connection   *protocol.Connection
	State        S
	Resources    []contract.Resource

	pos position[S]
	now func() time.Time
}

// Next is what a step decided.
type Next struct {
	to       string
	wait     time.Duration
	limit    time.Duration
	overdue  *protocol.Error
	progress string
	done     bool
	value    any
}

// Go moves on to another step.
func Go(to string) Next { return Next{to: to} }

// Finish ends the operation with its result.
func Finish(value any) Next { return Next{done: true, value: value} }

// Wait calls the same step again later. Past the limit the operation fails
// with overdue.
func Wait(every, limit time.Duration, progress string, overdue *protocol.Error) Next {
	return Next{wait: every, limit: limit, progress: progress, overdue: overdue}
}

// unusual is when somebody watching wants to know that nothing is stuck.
const unusual = 2 * time.Minute

// Step does one thing. It makes at most one creating call to the provider.
type Step[P, S any] func(ctx context.Context, op *Op[P, S]) (Next, error)

// Flow is a stepped operation.
type Flow[P, S any] struct {
	Version string
	// Format changes when State, a step name or a role name does.
	Format int
	First  string
	Steps  map[string]Step[P, S]
	// Read turns an older bookmark's data into this format.
	Read func(format int, data json.RawMessage) (json.RawMessage, error)
	Now  func() time.Time
}

// Handle answers one call.
func (f Flow[P, S]) Handle(ctx context.Context, req *protocol.Request) (any, error) {
	op, err := f.open(req)
	if err != nil {
		return nil, err
	}
	step, ok := f.Steps[op.pos.At]
	if !ok {
		return nil, protocol.Errorf(protocol.Internal, "The operation is at a step this module does not know.")
	}
	before := len(op.Resources)
	next, err := step(ctx, op)
	if err != nil {
		return f.fail(op, err, len(op.Resources) > before)
	}
	return f.answer(op, next)
}

func (f Flow[P, S]) open(req *protocol.Request) (*Op[P, S], error) {
	o := req.Operation
	if o == nil || o.Key == "" || o.Installation == "" {
		return nil, protocol.Invalid("operation", "This method needs an operation with a key and an installation.")
	}
	op := &Op[P, S]{Key: o.Key, Installation: o.Installation, Attempt: max(o.Attempt, 1),
		Connection: req.Connection, now: f.Now}
	if op.now == nil {
		op.now = time.Now
	}
	if err := json.Unmarshal(req.Params, &op.Params); err != nil {
		return nil, protocol.Invalid("params", "The parameters could not be read: %v", err)
	}
	if len(o.Resources) > 0 {
		if err := json.Unmarshal(o.Resources, &op.Resources); err != nil {
			return nil, protocol.Invalid("operation.resources", "The resources could not be read.")
		}
	}
	if len(o.Bookmark) == 0 || string(o.Bookmark) == "null" {
		op.pos.At, op.pos.Again = f.First, op.Attempt > 1
		return op, nil
	}
	return op, f.resume(op, o.Bookmark)
}

// resume puts the operation back where its bookmark says.
func (f Flow[P, S]) resume(op *Op[P, S], raw json.RawMessage) error {
	var b Bookmark
	if err := json.Unmarshal(raw, &b); err != nil {
		return protocol.Invalid("operation.bookmark", "The bookmark could not be read.")
	}
	if b.Format > f.Format {
		return protocol.Errorf(protocol.NewerBookmark,
			"This operation was started by version %s of the module, which is newer than this one. Update the module to go on, or clean up what was created.", b.By)
	}
	data := b.Data
	if b.Format < f.Format {
		if f.Read == nil {
			return protocol.Errorf(protocol.Internal, "This module cannot read a bookmark of format %d.", b.Format)
		}
		var err error
		if data, err = f.Read(b.Format, data); err != nil {
			return err
		}
	}
	if err := json.Unmarshal(data, &op.pos); err != nil {
		return protocol.Invalid("operation.bookmark", "The bookmark could not be read.")
	}
	op.State = op.pos.State
	return nil
}

func (f Flow[P, S]) answer(op *Op[P, S], next Next) (any, error) {
	if next.done {
		return Result{State: contract.Done, Resources: op.list(), Value: next.value}, nil
	}
	if next.to != "" {
		op.pos.At, op.pos.WaitingFrom, op.pos.SettleUntil = next.to, 0, 0
		return f.running(op, 0, next.progress)
	}
	if next.wait <= 0 {
		return nil, protocol.Errorf(protocol.Internal, "The step %q decided nothing.", op.pos.At)
	}
	now := op.now().UnixMilli()
	if op.pos.WaitingFrom == 0 {
		op.pos.WaitingFrom = now
	}
	if next.limit > 0 && now-op.pos.WaitingFrom > next.limit.Milliseconds() {
		overdue := next.overdue
		if overdue == nil {
			overdue = protocol.Errorf(protocol.Unavailable, "The provider took too long.")
		}
		return Result{State: contract.Failed, Resources: op.list(), Error: overdue}, nil
	}
	if next.progress != "" && now-op.pos.WaitingFrom > unusual.Milliseconds() {
		next.progress += ", which is taking longer than usual"
	}
	return f.running(op, next.wait, next.progress)
}

func (f Flow[P, S]) running(op *Op[P, S], after time.Duration, progress string) (any, error) {
	op.pos.State = op.State
	data, err := json.Marshal(op.pos)
	if err != nil {
		return nil, err
	}
	return Result{State: contract.Running, Resources: op.list(), RetryAfterMs: after.Milliseconds(),
		Progress: progress, Bookmark: &Bookmark{By: f.Version, Format: f.Format, Data: data}}, nil
}

// fail ends the operation, unless trying the same step again may work: then
// Flui calls once more with a higher attempt. What this call made is handed
// over first, or nobody would know of it.
func (f Flow[P, S]) fail(op *Op[P, S], err error, grew bool) (any, error) {
	var known *protocol.Error
	if !errors.As(err, &known) || known.Code == protocol.Timeout || known.Code == protocol.Unavailable ||
		known.Code == protocol.RateLimited || (known.Code == protocol.Conflict && known.Retryable) {
		if grew {
			return f.running(op, settlePoll, "")
		}
		return nil, err
	}
	return Result{State: contract.Failed, Resources: op.list(), Error: known}, nil
}

func (o *Op[P, S]) list() []contract.Resource {
	if o.Resources == nil {
		return []contract.Resource{}
	}
	return o.Resources
}

// Resource returns what this operation already made in a role.
func (o *Op[P, S]) Resource(t contract.ResourceType, role string) *contract.Resource {
	for i := range o.Resources {
		if o.Resources[i].Type == t && o.Resources[i].Role == role {
			return &o.Resources[i]
		}
	}
	return nil
}

// Forget drops a resource that is gone.
func (o *Op[P, S]) Forget(t contract.ResourceType, id string) {
	o.Resources = slices.DeleteFunc(o.Resources, func(r contract.Resource) bool { return r.Type == t && r.ID == id })
}

// Labels are the ones a resource in this role carries, added to the caller's.
func (o *Op[P, S]) Labels(role string, extra contract.Labels) contract.Labels {
	out := contract.Labels{}
	for k, v := range extra {
		out[k] = v
	}
	out[contract.LabelManagedBy] = contract.ManagedByFlui
	out[contract.LabelInstallation] = o.Installation
	out[contract.LabelKey] = o.Key
	out[contract.LabelRole] = role
	return out
}

// Creation is one resource to make at most once.
type Creation struct {
	Type contract.ResourceType
	Role string
	// Find looks for it by installation, key and role. Leave it out only when
	// Create carries a token the provider itself honours.
	Find func(ctx context.Context) (*contract.Resource, error)
	// Create makes it.
	Create func(ctx context.Context) (*contract.Resource, error)
	// Settle is how long the provider may take to show a new resource.
	Settle time.Duration
}

// OrWait is the wait Create answered, or nothing beside an error.
func OrWait(w *Next) Next {
	if w == nil {
		return Next{}
	}
	return *w
}

const settlePoll = 2 * time.Second

// Create makes a resource once, whatever happened to the calls before this
// one. When it answers a Next, the step returns it as is.
func (o *Op[P, S]) Create(ctx context.Context, c Creation) (*contract.Resource, *Next, error) {
	if r, err := o.recorded(ctx, c); r != nil || err != nil {
		return r, nil, err
	}
	if c.Find != nil {
		if r, wait, err := o.leftBehind(ctx, c); r != nil || wait != nil || err != nil {
			return r, wait, err
		}
	}
	made, err := c.Create(ctx)
	if err != nil {
		return nil, nil, err
	}
	// This computer's clock, not the provider's: Young compares with it.
	made.CreatedAt = o.now().UTC()
	return o.record(c, made), nil, nil
}

// recorded is the resource already written down, unless the provider shows
// that it is gone.
func (o *Op[P, S]) recorded(ctx context.Context, c Creation) (*contract.Resource, error) {
	r := o.Resource(c.Type, c.Role)
	unsure := o.Attempt > 1 || o.pos.Again
	if r == nil || !unsure || c.Find == nil {
		return r, nil
	}
	found, err := c.Find(ctx)
	if err != nil {
		return nil, err
	}
	if found != nil && found.ID == r.ID || o.Young(r, c.Settle) {
		return r, nil
	}
	o.Forget(c.Type, r.ID)
	return nil, nil
}

// leftBehind is what an attempt made without being able to say so. After one
// that was cut short, the provider gets time to show it.
func (o *Op[P, S]) leftBehind(ctx context.Context, c Creation) (*contract.Resource, *Next, error) {
	found, err := c.Find(ctx)
	if err != nil {
		return nil, nil, err
	}
	if found != nil {
		return o.record(c, found), nil, nil
	}
	now := o.now().UnixMilli()
	if o.Attempt > 1 || o.pos.Again && o.pos.SettleUntil == 0 {
		o.pos.SettleUntil = now + c.Settle.Milliseconds()
	}
	if now < o.pos.SettleUntil {
		return nil, &Next{wait: min(settlePoll, max(c.Settle/4, time.Millisecond)), progress: "Checking what the last attempt left"}, nil
	}
	return nil, nil, nil
}

func (o *Op[P, S]) record(c Creation, r *contract.Resource) *contract.Resource {
	r.Type, r.Role, r.Key = c.Type, c.Role, o.Key
	if r.CreatedAt.IsZero() {
		r.CreatedAt = o.now().UTC()
	}
	o.Resources = append(o.Resources, *r)
	return &o.Resources[len(o.Resources)-1]
}

// Young reports whether a resource is recent enough that the provider may not
// show it yet, so "not found" does not mean it is gone.
func (o *Op[P, S]) Young(r *contract.Resource, settle time.Duration) bool {
	return !r.CreatedAt.IsZero() && o.now().Sub(r.CreatedAt) < settle
}

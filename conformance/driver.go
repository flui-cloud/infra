// Package conformance tries a module the way Flui uses it: as a process, one
// call at a time, with the process or the answer lost at the worst moments.
package conformance

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

var errLost = errors.New("the module ended without an answer")

// Process is a running module.
type Process struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	mu     sync.Mutex
	next   int
	wait   map[string]chan answer
	closed chan struct{}
	Logs   *Transcript
	Said   *Transcript
}

// Transcript keeps what a module wrote.
type Transcript struct {
	mu   sync.Mutex
	text []byte
}

func (t *Transcript) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.text = append(t.text, p...)
	return len(p), nil
}

func (t *Transcript) String() string { t.mu.Lock(); defer t.mu.Unlock(); return string(t.text) }

type answer struct {
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *protocol.Error `json:"error"`
}

// Start runs the module and greets it.
func Start(path string) (*Process, error) {
	p := &Process{cmd: exec.Command(path, "serve"), wait: map[string]chan answer{}, closed: make(chan struct{}),
		Logs: &Transcript{}, Said: &Transcript{}}
	p.cmd.Env = []string{}
	p.cmd.Stderr = p.Logs
	in, err := p.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := p.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p.in = in
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	go p.listen(out)
	_, err = p.Call("hello", nil, map[string]any{"contracts": []string{protocol.Version}}, nil, 5*time.Second)
	return p, err
}

func (p *Process) listen(out io.Reader) {
	defer close(p.closed)
	lines := bufio.NewReader(out)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return
		}
		_, _ = p.Said.Write(line)
		var a answer
		if json.Unmarshal(line, &a) != nil {
			return
		}
		p.mu.Lock()
		ch := p.wait[a.ID]
		delete(p.wait, a.ID)
		p.mu.Unlock()
		if ch != nil {
			ch <- a
		}
	}
}

// Call sends one request. A module that ends first answers errLost.
func (p *Process) Call(method string, c *protocol.Connection, params any, op *protocol.Operation, timeout time.Duration) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.next++
	id := fmt.Sprint(p.next)
	ch := make(chan answer, 1)
	p.wait[id] = ch
	p.mu.Unlock()
	line, err := json.Marshal(protocol.Request{ID: id, Method: method, TimeoutMs: int(timeout.Milliseconds()), Connection: c, Params: raw, Operation: op})
	if err != nil {
		return nil, err
	}
	if _, err := p.in.Write(append(line, '\n')); err != nil {
		return nil, errLost
	}
	select {
	case a := <-ch:
		if a.Error != nil {
			return nil, a.Error
		}
		return a.Result, nil
	case <-p.closed:
		return nil, errLost
	case <-time.After(timeout + 5*time.Second):
		return nil, errors.New("the module did not keep to the time it was given")
	}
}

// Kill ends the module at once.
func (p *Process) Kill() { _ = p.cmd.Process.Kill(); _ = p.cmd.Wait() }

// Close ends the module the way Flui does and says how long it took.
func (p *Process) Close() (time.Duration, error) {
	begin := time.Now()
	_ = p.in.Close()
	<-p.closed
	return time.Since(begin), p.cmd.Wait()
}

// Record is what Flui stores about an operation between calls.
type Record struct {
	Method    string
	Params    any
	Operation protocol.Operation
}

// NewRecord starts an operation.
func NewRecord(method, installation, key string, params any) *Record {
	return &Record{Method: method, Params: params, Operation: protocol.Operation{Key: key, Installation: installation, Step: 1, Attempt: 1}}
}

// Outcome is one answer of a stepped operation.
type Outcome struct {
	State        contract.OperationState `json:"state"`
	Bookmark     json.RawMessage         `json:"bookmark"`
	Resources    []contract.Resource     `json:"resources"`
	RetryAfterMs int64                   `json:"retryAfterMs"`
	Value        json.RawMessage         `json:"value"`
	Error        *protocol.Error         `json:"error"`
}

// Advance makes one call and stores its answer, as Flui does. When the answer
// is lost or asks to try again, only the attempt changes.
func (r *Record) Advance(p *Process, c *protocol.Connection, timeout time.Duration) (*Outcome, error) {
	raw, err := p.Call(r.Method, c, r.Params, &r.Operation, timeout)
	if err != nil {
		r.Operation.Attempt++
		return nil, err
	}
	var o Outcome
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, err
	}
	resources, err := json.Marshal(o.Resources)
	if err != nil {
		return nil, err
	}
	r.Operation.Bookmark, r.Operation.Resources = o.Bookmark, resources
	r.Operation.Step++
	r.Operation.Attempt = 1
	return &o, nil
}

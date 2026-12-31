package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"time"

	"github.com/flui-cloud/infra/protocol"
)

const (
	helloTime = 10 * time.Second
	// answerMargin is kept from a module, so it can still say that the
	// provider was slow before it is stopped.
	answerMargin = 3 * time.Second
	closeGrace   = 2 * time.Second
)

var errEnded = errors.New("the provider module ended without an answer")

// Session is one running module. It serves one challenge and then ends, so no
// credential stays in memory between two of them.
type Session struct {
	module Module
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Scanner
	stop   context.CancelFunc
	last   int
}

type answer struct {
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *protocol.Error `json:"error"`
}

// Start runs the module and greets it. The end of ctx kills it.
func (m Module) Start(ctx context.Context) (*Session, error) {
	ctx, stop := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, m.path, "serve")
	cmd.Env, cmd.Dir, cmd.WaitDelay = []string{}, "/", closeGrace
	in, err := cmd.StdinPipe()
	if err != nil {
		stop()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		stop()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		stop()
		return nil, fmt.Errorf("the %s module could not be started: %w", m.ID, err)
	}
	s := &Session{module: m, cmd: cmd, in: in, out: bufio.NewScanner(out), stop: stop}
	s.out.Buffer(make([]byte, 4<<10), protocol.MaxLineBytes)
	if err := s.greet(ctx); err != nil {
		stop()
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Session) greet(ctx context.Context) error {
	late := time.AfterFunc(helloTime, s.stop)
	defer late.Stop()
	var hello protocol.Hello
	if err := s.Call(ctx, "hello", nil, map[string][]string{"contracts": {protocol.Version}}, &hello); err != nil {
		return err
	}
	if hello.Provider != s.module.ID || hello.Contract != protocol.Version {
		return fmt.Errorf("the module of %s answered as %s with contract %s", s.module.ID, hello.Provider, hello.Contract)
	}
	return nil
}

// Call sends one request and waits for its answer. It is not for use by more
// than one goroutine.
func (s *Session) Call(ctx context.Context, method string, c *protocol.Connection, params, result any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	s.last++
	req := protocol.Request{ID: strconv.Itoa(s.last), Method: method, Connection: c, Params: raw}
	if end, ok := ctx.Deadline(); ok {
		req.TimeoutMs = int(max(time.Until(end)-answerMargin, time.Millisecond).Milliseconds())
	}
	line, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if len(line) >= protocol.MaxLineBytes {
		return errors.New("the request is too long for a provider module")
	}
	if _, err := s.in.Write(append(line, '\n')); err != nil {
		return s.lost(ctx)
	}
	for s.out.Scan() {
		var a answer
		if json.Unmarshal(s.out.Bytes(), &a) != nil {
			s.stop()
			return errors.New("the provider module answered something that is not JSON")
		}
		switch {
		case a.ID != req.ID:
		case a.Error != nil:
			return a.Error
		case result == nil:
			return nil
		default:
			return json.Unmarshal(a.Result, result)
		}
	}
	err = s.out.Err()
	late := ctx.Err() != nil
	s.stop()
	if errors.Is(err, bufio.ErrTooLong) && !late {
		return errors.New("the provider module answered more than it may")
	}
	return s.lost(ctx)
}

func (s *Session) lost(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return protocol.Errorf(protocol.Timeout, "The provider module did not answer in time.")
	}
	return errEnded
}

// Close lets the module end, and kills it if it does not.
func (s *Session) Close() {
	_ = s.in.Close()
	force := time.AfterFunc(closeGrace, s.stop)
	_ = s.cmd.Wait()
	force.Stop()
	s.stop()
}

package protocol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type client struct {
	t    *testing.T
	in   *io.PipeWriter
	out  *bufio.Reader
	logs *safeBuffer
	done chan error
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func dial(t *testing.T, methods map[string]Handler, greet bool) *client {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &client{t: t, in: inW, out: bufio.NewReader(outR), logs: &safeBuffer{}, done: make(chan error, 1)}
	s := &Server{Provider: "test", Version: "1.2.3", Methods: methods}
	go func() {
		err := s.Serve(context.Background(), inR, outW, c.logs)
		_ = outW.Close()
		_ = inR.Close()
		c.done <- err
	}()
	t.Cleanup(func() { _ = inW.Close() })
	if greet {
		c.send(`{"id":"h","method":"hello","params":{"contracts":["0.1"]}}`)
		c.read()
	}
	return c
}

func (c *client) send(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, line+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

type reply struct {
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *Error          `json:"error"`
	raw    string
}

func (c *client) read() reply {
	c.t.Helper()
	line, err := c.out.ReadString('\n')
	if err != nil {
		c.t.Fatalf("no answer: %v", err)
	}
	r := reply{raw: line}
	if err := json.Unmarshal([]byte(line), &r); err != nil {
		c.t.Fatal(err)
	}
	return r
}

func TestHello(t *testing.T) {
	c := dial(t, nil, false)
	c.send(`{"id":"1","method":"hello","params":{"contracts":["9.0","0.1"]}}`)
	if got := string(c.read().Result); got != `{"provider":"test","version":"1.2.3","contract":"0.1"}` {
		t.Fatal(got)
	}
}

func TestHelloWithoutACommonVersionEnds(t *testing.T) {
	c := dial(t, nil, false)
	c.send(`{"id":"1","method":"hello","params":{"contracts":["9.0"]}}`)
	if r := c.read(); r.Error == nil || r.Error.Code != UnsupportedContract {
		t.Fatal(r.raw)
	}
	if err := <-c.done; err == nil {
		t.Fatal("the module kept running")
	}
}

func TestNothingBeforeHello(t *testing.T) {
	c := dial(t, map[string]Handler{"x": func(context.Context, *Request) (any, error) { t.Error("called"); return nil, nil }}, false)
	c.send(`{"id":"1","method":"x"}`)
	if r := c.read(); r.Error == nil || r.Error.Code != InvalidRequest {
		t.Fatal(r.raw)
	}
}

func TestAnswersComeBackOutOfOrder(t *testing.T) {
	release := make(chan struct{})
	c := dial(t, map[string]Handler{
		"slow": func(context.Context, *Request) (any, error) { <-release; return "slow", nil },
		"fast": func(context.Context, *Request) (any, error) { return "fast", nil },
	}, true)
	c.send(`{"id":"a","method":"slow"}`)
	c.send(`{"id":"b","method":"fast"}`)
	if r := c.read(); r.ID != "b" {
		t.Fatal(r.raw)
	}
	close(release)
	if r := c.read(); r.ID != "a" {
		t.Fatal(r.raw)
	}
}

func waits(ctx context.Context, _ *Request) (any, error) { <-ctx.Done(); return nil, ctx.Err() }

func TestTimeout(t *testing.T) {
	c := dial(t, map[string]Handler{"wait": waits}, true)
	c.send(`{"id":"a","method":"wait","timeoutMs":20}`)
	if r := c.read(); r.Error == nil || r.Error.Code != Timeout || !r.Error.Retryable {
		t.Fatal(r.raw)
	}
}

func TestClosingTheInputEndsPendingWork(t *testing.T) {
	c := dial(t, map[string]Handler{"wait": waits}, true)
	c.send(`{"id":"a","method":"wait"}`)
	_ = c.in.Close()
	if r := c.read(); r.ID != "a" || r.Error == nil {
		t.Fatal(r.raw)
	}
	select {
	case err := <-c.done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the module did not end")
	}
}

func TestSecretsNeverLeave(t *testing.T) {
	c := dial(t, map[string]Handler{"leak": func(ctx context.Context, req *Request) (any, error) {
		all := req.Connection.Secrets["password"] + " " + req.Connection.Secrets["pem"]
		Log(ctx).Info("calling", "header", all)
		if string(req.Params) == `"fail"` {
			return nil, errors.New("refused: " + all)
		}
		return map[string]string{"echo": all}, nil
	}}, true)
	conn := `"connection":{"secrets":{"password":"s3cr\"et/+value","pem":"-----BEGIN-----\nQUJDREVGR0hJSktMTU5PUA==\n-----END-----"}}`
	c.send(`{"id":"a","method":"leak",` + conn + `}`)
	first := c.read()
	c.send(`{"id":"b","method":"leak","params":"fail",` + conn + `}`)
	second := c.read()
	if first.Error == nil || first.Error.Code != Internal {
		t.Fatalf("a result with a secret was sent: %s", first.raw)
	}
	for _, text := range []string{second.raw, c.logs.String()} {
		if !strings.Contains(text, mask) || strings.Contains(text, "s3cr") || strings.Contains(text, "QUJDREVG") {
			t.Fatal(text)
		}
	}
	if strings.Contains(first.raw, "s3cr") {
		t.Fatal(first.raw)
	}
}

func TestAPanicFailsOnlyItsRequest(t *testing.T) {
	c := dial(t, map[string]Handler{
		"boom": func(context.Context, *Request) (any, error) { panic("boom") },
		"ok":   func(context.Context, *Request) (any, error) { return nil, nil },
	}, true)
	c.send(`{"id":"a","method":"boom"}`)
	if r := c.read(); r.Error == nil || r.Error.Code != Internal {
		t.Fatal(r.raw)
	}
	c.send(`{"id":"b","method":"ok"}`)
	if r := c.read(); r.Error != nil || string(r.Result) != "{}" {
		t.Fatal(r.raw)
	}
}

func TestUnknownMethodAndInvalidInput(t *testing.T) {
	c := dial(t, nil, true)
	c.send(`{"id":"a","method":"nope"}`)
	if r := c.read(); r.Error == nil || r.Error.Code != NotSupported {
		t.Fatal(r.raw)
	}
	c.send(`not json`)
	if err := <-c.done; err == nil {
		t.Fatal("invalid input was accepted")
	}
}

func TestALineTooLongEndsTheModule(t *testing.T) {
	c := dial(t, nil, true)
	go func() { _, _ = io.WriteString(c.in, strings.Repeat("x", MaxLineBytes+1)+"\n") }()
	if err := <-c.done; err == nil {
		t.Fatal("an oversized line was accepted")
	}
}

func TestKeysFitInALabel(t *testing.T) {
	for key, ok := range map[string]bool{"server-1": true, "a": true, strings.Repeat("a", 63): true, strings.Repeat("a", 64): false,
		"server/c1/node": false, "": false, "a b": false, "-a": false} {
		_, err := call(context.Background(), func(context.Context, *Request) (any, error) { return 1, nil },
			&Request{Operation: &Operation{Key: key}})
		if ok != (err == nil) || !ok && !Is(err, InvalidRequest) {
			t.Errorf("%q: %v", key, err)
		}
	}
}

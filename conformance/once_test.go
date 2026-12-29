package conformance

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/flui-cloud/infra/internal/fakehetzner"
	"github.com/flui-cloud/infra/protocol"
)

// refusing passes calls on to a simulated provider and answers the chosen ones
// itself, counting them. The libraries of the providers like to send a call
// again on their own: a machine asked for twice is paid for twice.
type refusing struct {
	provider http.Handler
	chosen   func(*http.Request) bool
	answer   http.HandlerFunc
	seen     atomic.Int64
}

func (p *refusing) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.chosen(r) {
		p.provider.ServeHTTP(w, r)
		return
	}
	p.seen.Add(1)
	p.answer(w, r)
}

// cut ends the connection without an answer, so nobody knows what was made.
func cut(w http.ResponseWriter, _ *http.Request) {
	if c, _, err := http.NewResponseController(w).Hijack(); err == nil {
		_ = c.Close()
	}
}

func saying(status int, kind, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", kind)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestHetznerIsAskedOnce(t *testing.T) {
	t.Parallel()
	path := build(t, "flui-provider-hetzner", nil)
	const j = "application/json"
	for name, answer := range map[string]http.HandlerFunc{
		"no answer": cut, "too many calls": saying(429, j, `{"error":{"code":"rate_limit_exceeded","message":"x"}}`),
		"something else going on": saying(409, j, `{"error":{"code":"conflict","message":"x"}}`),
		"too slow":                saying(504, j, `{"error":{"code":"timeout","message":"x"}}`), "a broken gateway": saying(502, "text/html", "<html>"),
	} {
		t.Run(name, func(t *testing.T) {
			p := &refusing{provider: fakehetzner.New(), chosen: func(*http.Request) bool { return true }, answer: answer}
			s := httptest.NewServer(p)
			t.Cleanup(s.Close)
			m, err := Start(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(m.Kill)
			c := &protocol.Connection{ID: "c", Secrets: map[string]string{"token": fakehetzner.Token}, Settings: map[string]string{"address": s.URL}}
			_, err = m.Call("connection.check", c, nil, nil, 10*time.Second)
			e, ok := err.(*protocol.Error)
			if !ok || !e.Retryable || p.seen.Load() != 1 {
				t.Fatalf("asked %d times: %v", p.seen.Load(), err)
			}
		})
	}
}

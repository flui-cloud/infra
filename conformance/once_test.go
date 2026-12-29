package conformance

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeaws"
	"github.com/flui-cloud/infra/internal/fakehetzner"
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/protocol"
)

// refusing passes calls on to a simulated provider and answers the chosen ones
// itself, counting them. The libraries of the providers like to send a call
// again on their own: a machine asked for twice is paid for twice.
type refusing struct {
	provider http.Handler
	chosen   func(r *http.Request, body string) bool
	answer   http.HandlerFunc
	seen     atomic.Int64
}

func (p *refusing) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	if !p.chosen(r, string(body)) {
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

// once is one call that has to reach the provider a single time, however it
// goes wrong.
type once struct {
	method string
	params any
	making bool
	// times is how often it may be asked, when that is not once.
	times      int64
	connection *protocol.Connection
	provider   func() http.Handler
	chosen     func(r *http.Request, body string) bool
	answers    map[string]http.HandlerFunc
}

func (o once) try(t *testing.T, path string) {
	for name, answer := range o.answers {
		t.Run(o.method+": "+name, func(t *testing.T) {
			t.Parallel()
			p := &refusing{provider: o.provider(), chosen: o.chosen, answer: answer}
			s := httptest.NewServer(p)
			t.Cleanup(s.Close)
			m, err := Start(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(m.Kill)
			c := *o.connection
			c.Settings = map[string]string{"address": s.URL, "authUrl": s.URL + "/v3"}
			for k, v := range o.connection.Settings {
				c.Settings[k] = v
			}
			if o.making {
				err = o.until(p, NewRecord(o.method, home, strings.ReplaceAll("k-"+name, " ", "-"), o.params), m, &c)
			} else {
				_, err = m.Call(o.method, &c, o.params, nil, 10*time.Second)
			}
			if p.seen.Load() != max(o.times, 1) || !o.making && err == nil {
				t.Fatalf("asked %d times: %v", p.seen.Load(), err)
			}
		})
	}
}

// until takes an operation as far as the chosen call, and no further.
func (o once) until(p *refusing, r *Record, m *Process, c *protocol.Connection) error {
	for range 20 {
		if _, err := r.Advance(m, c, 10*time.Second); err != nil || p.seen.Load() > 0 {
			return err
		}
	}
	return nil
}

func every(*http.Request, string) bool { return true }

func TestHetznerIsAskedOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	once{method: "connection.check", provider: func() http.Handler { return fakehetzner.New() }, chosen: every,
		connection: &protocol.Connection{ID: "c", Secrets: map[string]string{"token": fakehetzner.Token}},
		answers: map[string]http.HandlerFunc{
			"no answer": cut, "too many calls": saying(429, j, `{"error":{"code":"rate_limit_exceeded","message":"x"}}`),
			"something else going on": saying(409, j, `{"error":{"code":"conflict","message":"x"}}`),
			"too slow":                saying(504, j, `{"error":{"code":"timeout","message":"x"}}`), "a broken gateway": saying(502, "text/html", "<html>"),
		}}.try(t, build(t, "flui-provider-hetzner", nil))
}

func TestAWSIsAskedOnce(t *testing.T) {
	t.Parallel()
	path := build(t, "flui-provider-aws", hastyAWS)
	c := &protocol.Connection{ID: "c", Secrets: map[string]string{"secretAccessKey": fakeaws.Secret}, Settings: map[string]string{"accessKeyId": fakeaws.KeyID}}
	said := func(status int, code string) http.HandlerFunc {
		return saying(status, "text/xml", "<Response><Errors><Error><Code>"+code+"</Code><Message>x</Message></Error></Errors></Response>")
	}
	answers := map[string]http.HandlerFunc{"no answer": cut, "too many calls": said(503, "RequestLimitExceeded"), "a failure": said(500, "InternalError"), "a broken gateway": saying(502, "text/html", "<html>")}
	once{method: "connection.check", provider: func() http.Handler { return fakeaws.New() }, chosen: every, connection: c, answers: answers}.try(t, path)
	once{method: "networks.create", params: awsNetwork, making: true, provider: func() http.Handler { return fakeaws.New() }, connection: c, answers: answers,
		chosen: func(_ *http.Request, body string) bool { return strings.Contains(body, "Action=CreateVpc&") }}.try(t, path)
	once{method: "servers.create", params: plain, making: true, provider: func() http.Handler { return fakeaws.New() }, connection: c, answers: answers,
		chosen: func(_ *http.Request, body string) bool { return strings.Contains(body, "Action=RunInstances&") }}.try(t, path)
}

func TestOVHIsAskedOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	path := build(t, "flui-provider-ovh", hurried)
	c := &protocol.Connection{ID: "c", Secrets: map[string]string{"password": fakeopenstack.Password}, Settings: map[string]string{"username": fakeopenstack.Username}}
	answers := map[string]http.HandlerFunc{"no answer": cut, "too many calls": saying(429, j, `{"overLimit":{"code":429,"message":"rate"}}`),
		"a failure": saying(500, j, `{"computeFault":{"code":500,"message":"x"}}`), "a broken gateway": saying(502, "text/html", "<html>")}
	once{method: "connection.check", provider: func() http.Handler { return fakeopenstack.New() }, chosen: every, connection: c, answers: answers}.try(t, path)
	network := contract.CreateNetworkParams{Name: "net-1", Range: "10.0.0.0/16", Location: "GRA", Subnets: []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "GRA"}}}
	for method, one := range map[string]struct {
		params any
		path   string
	}{"servers.create": {ovhServer, "/compute/servers"}, "networks.create": {network, "/network/v2.0/networks"}} {
		once{method: method, params: one.params, making: true, provider: func() http.Handler { return fakeopenstack.New() }, connection: c, answers: answers,
			chosen: func(r *http.Request, _ string) bool {
				return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, one.path)
			}}.try(t, path)
	}
	// Go itself asks again for a page whose connection was closed, which makes nothing.
	delete(answers, "no answer")
	once{method: "servers.list", params: contract.ListParams{}, provider: func() http.Handler { return fakeopenstack.New() }, connection: c, answers: answers,
		chosen: func(r *http.Request, _ string) bool { return strings.HasPrefix(r.URL.Path, "/GRA11/compute/") }}.try(t, path)
	// A refused sign-in means that nothing was made: it is renewed, one time.
	once{method: "networks.create", params: network, making: true, times: 2, provider: func() http.Handler { return fakeopenstack.New() }, connection: c,
		answers: map[string]http.HandlerFunc{"a refused sign-in": saying(401, j, `{"error":{"code":401,"message":"x"}}`)},
		chosen: func(r *http.Request, _ string) bool {
			return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/network/v2.0/networks")
		}}.try(t, path)
}

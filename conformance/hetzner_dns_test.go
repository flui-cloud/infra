package conformance

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakehetzner"
	"github.com/flui-cloud/infra/protocol"
)

type hetznerDomain struct {
	domain
	account *fakehetzner.Account
}

func openHetzner(t *testing.T, path string) hetznerDomain {
	t.Helper()
	account := fakehetzner.New()
	s := httptest.NewServer(account)
	t.Cleanup(s.Close)
	p, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Kill)
	c := &protocol.Connection{ID: "c", Secrets: map[string]string{"token": fakehetzner.Token}, Settings: map[string]string{"address": s.URL}}
	return hetznerDomain{domain{t, p, c, func() int { return int(account.Writes.Load()) }, true, false}, account}
}

func TestHetznerDNS(t *testing.T) {
	t.Parallel()
	path := build(t, "flui-provider-hetzner", nil)
	writesDNS(t, func(t *testing.T) domain { return openHetzner(t, path).domain })
	try := func(name string, f func(hetznerDomain, *testing.T)) {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(openHetzner(t, path), t) })
	}

	try("too short a time", func(d hetznerDomain, t *testing.T) {
		if err := d.call("dns.create", contract.DNSRecordParams{Record: contract.DNSRecord{Zone: zone, Name: "a", Type: "A", Value: "203.0.113.1", TTL: 5}}, nil); !protocol.Is(err, protocol.InvalidRequest) {
			t.Errorf("%v", err)
		}
	})
	try("a change Hetzner could not make", func(d hetznerDomain, t *testing.T) {
		d.account.FailActions = true
		err := d.call("dns.create", txt("x"), nil)
		if e, ok := err.(*protocol.Error); !ok || e.Code != protocol.Unavailable || e.Provider.Code != "action_failed" {
			t.Fatalf("%v", err)
		}
		if d.account.Writes.Load() != 1 {
			t.Fatal("it was asked again")
		}
	})
}

func TestHetznerWritesDNSOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	path := build(t, "flui-provider-hetzner", nil)
	once{method: "dns.create", params: txt("x"), provider: func() http.Handler { return fakehetzner.New() },
		connection: &protocol.Connection{ID: "c", Secrets: map[string]string{"token": fakehetzner.Token}},
		chosen:     func(r *http.Request, _ string) bool { return r.Method == http.MethodPost },
		answers: map[string]http.HandlerFunc{
			"no answer": cut, "too many calls": saying(429, j, `{"error":{"code":"rate_limit_exceeded","message":"x"}}`),
			"a failure": saying(500, j, `{"error":{"code":"server_error","message":"x"}}`), "a broken gateway": saying(502, "text/html", "<html>"),
			"refused for good": saying(422, j, `{"error":{"code":"invalid_input","message":"x"}}`),
		}}.try(t, path)
}

package conformance

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeazure"
	"github.com/flui-cloud/infra/internal/fakegoogle"
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/internal/fakeoracle"
	"github.com/flui-cloud/infra/internal/fakevultr"
	"github.com/flui-cloud/infra/protocol"
)

// TestDNSWaitsItsTurn has the provider refuse one call in five, as one does
// whose limit is shared by the whole account.
func TestDNSWaitsItsTurn(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	google, oracle, ovh := fakegoogle.New(), fakeoracle.New(), fakeopenstack.New()
	for name, one := range map[string]struct {
		cloud  http.Handler
		writes func() int
		c      *protocol.Connection
		hasty  map[string]string
		answer http.HandlerFunc
	}{
		"google": {google, google.Writes, &protocol.Connection{ID: "c", Secrets: map[string]string{"serviceAccountKey": google.Key()}}, hastyGoogle,
			saying(429, j, `{"error":{"code":429,"message":"x","errors":[{"reason":"rateLimitExceeded","message":"x"}]}}`)},
		"azure":  {nil, nil, signedIn(), hastyAzure, saying(429, j, `{"code":"TooManyRequests","message":"x"}`)},
		"oracle": {oracle, oracle.Writes, opening(oracle), hastyOracle, saying(429, j, `{"code":"TooManyRequests","message":"x"}`)},
		"ovh":    {ovh, ovh.Writes, domainKey(), hurried, saying(429, j, `{"class":"Client::TooManyRequests","message":"x"}`)},
		"vultr":  {nil, nil, &protocol.Connection{ID: "c", Secrets: map[string]string{"token": fakevultr.Token}}, hastyVultr, saying(429, j, `{"error":"Rate limit reached","status":429}`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			switch name {
			case "azure":
				cloud := fakeazure.New()
				one.cloud, one.writes = cloud, cloud.Writes
			case "vultr":
				cloud := fakevultr.New()
				one.cloud, one.writes = cloud, cloud.Writes
			}
			var seen atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Vultr's module sends a read again by itself, and Azure's library
				// keeps a refused sign-in for half a minute.
				if r.Method == http.MethodGet && name == "vultr" || strings.HasSuffix(r.URL.Path, "/token") {
					one.cloud.ServeHTTP(w, r)
					return
				}
				if seen.Add(1)%5 == 1 {
					one.answer(w, r)
					return
				}
				one.cloud.ServeHTTP(w, r)
			}))
			defer server.Close()
			p, err := Start(build(t, "flui-provider-"+name, one.hasty))
			if err != nil {
				t.Fatal(err)
			}
			defer p.Kill()
			c := *one.c
			c.Settings = maps.Clone(c.Settings)
			if c.Settings == nil {
				c.Settings = map[string]string{}
			}
			c.Settings["address"] = server.URL
			d := domain{t: t, process: p, c: &c, writes: one.writes}
			d.must("dns.create", txt("x"), nil)
			d.expect(challenge, "TXT", `"x"`)
			d.must("dns.zones", nil, &contract.DNSZonesResult{})
			if d.writes() != 1 {
				t.Fatalf("%d writes", d.writes())
			}
		})
	}
}

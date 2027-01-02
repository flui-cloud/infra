package conformance

import (
	"net/http"
	"strings"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakegoogle"
	"github.com/flui-cloud/infra/protocol"
)

type googleDomain struct {
	domain
	cloud *fakegoogle.Cloud
}

func openGoogle(t *testing.T, path string) googleDomain {
	t.Helper()
	cloud, c := googleAccount(t)
	p, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Kill)
	return googleDomain{domain{t, p, c, cloud.Writes, false, false}, cloud}
}

func TestGoogleDNS(t *testing.T) {
	t.Parallel()
	path := build(t, "flui-provider-google", hastyGoogle)
	writesDNS(t, func(t *testing.T) domain { return openGoogle(t, path).domain })
	try := func(name string, f func(googleDomain, *testing.T)) {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(openGoogle(t, path), t) })
	}

	try("the public domains only", func(d googleDomain, t *testing.T) {
		d.keeps([]string{"main " + zone, "twice-1 " + fakegoogle.Twice, "twice-2 " + fakegoogle.Twice}, fakegoogle.Hidden, fakegoogle.Twice)
	})
	try("every record, over many pages", func(d googleDomain, t *testing.T) {
		d.must("dns.create", record("*.apps", "A", "203.0.113.20"), nil)
		d.lists("*.apps/A:203.0.113.20", "@/A:203.0.113.10", "@/A:203.0.113.11", "@/NS:ns-cloud-a1.googledomains.com.", "www/CNAME:example.test.")
		d.expect("@", "", "203.0.113.10", "203.0.113.11", "ns-cloud-a1.googledomains.com.")
	})
	try("names up to their last dot", func(d googleDomain, t *testing.T) { d.dotted() })
	try("what Google sends elsewhere", func(d googleDomain, t *testing.T) {
		err := d.call("dns.set", contract.SetDNSParams{Zone: zone, Name: "near", Type: "A", Values: []string{"203.0.113.1"}}, nil)
		if !protocol.Is(err, protocol.Conflict) || !strings.Contains(err.Error(), "routing policy") || d.writes() != 0 {
			t.Errorf("%v", err)
		}
	})
	try("a name that is already another one", func(d googleDomain, t *testing.T) {
		if err := d.call("dns.create", record("www", "A", "203.0.113.1"), nil); !protocol.Is(err, protocol.InvalidRequest) || !strings.Contains(err.Error(), "CNAME") {
			t.Fatalf("%v", err)
		}
	})
	try("a key that may not", func(d googleDomain, t *testing.T) {
		d.cloud.SetFaults(fakegoogle.Faults{Denied: "dns.managedZones.list"})
		err := d.call("dns.zones", nil, nil)
		if e, ok := err.(*protocol.Error); !ok || e.Code != protocol.PermissionDenied || e.Permission != "dns.managedZones.list" {
			t.Fatalf("%v", err)
		}
		d.cloud.SetFaults(fakegoogle.Faults{Off: []string{"dns"}})
		if err := d.call("dns.zones", nil, nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "is off") {
			t.Fatalf("%v", err)
		}
	})
}

func TestGoogleWritesDNSOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	said := func(status int, reason string) http.HandlerFunc {
		return saying(status, j, `{"error":{"code":1,"message":"x","errors":[{"reason":"`+reason+`","message":"x"}]}}`)
	}
	once{method: "dns.create", params: txt("x"), provider: func() http.Handler { return fakegoogle.New() },
		connection: &protocol.Connection{ID: "c", Secrets: map[string]string{"serviceAccountKey": fakegoogle.New().Key()}},
		chosen:     func(r *http.Request, _ string) bool { return r.Method == http.MethodPost },
		answers: map[string]http.HandlerFunc{"no answer": cut, "a failure": said(503, "backendError"),
			"a broken gateway": saying(502, "text/html", "<html>"), "refused for good": said(400, "invalid")},
	}.try(t, build(t, "flui-provider-google", hastyGoogle))
}

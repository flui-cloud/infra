package conformance

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakehetzner"
	"github.com/flui-cloud/infra/protocol"
)

const zone, challenge = "example.test", "_acme-challenge"

type domain struct {
	t       *testing.T
	process *Process
	account *fakehetzner.Account
	c       *protocol.Connection
}

func openDomain(t *testing.T, path string) domain {
	t.Helper()
	account := fakehetzner.New()
	s := httptest.NewServer(account)
	t.Cleanup(s.Close)
	p, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Kill)
	return domain{t, p, account, &protocol.Connection{ID: "c", Secrets: map[string]string{"token": fakehetzner.Token}, Settings: map[string]string{"address": s.URL}}}
}

func (d domain) call(method string, params, out any) error {
	raw, err := d.process.Call(method, d.c, params, nil, 20*time.Second)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (d domain) must(method string, params, out any) {
	d.t.Helper()
	if err := d.call(method, params, out); err != nil {
		d.t.Fatalf("%s: %v", method, err)
	}
}

func (d domain) holds(name, kind string) []contract.DNSRecord {
	d.t.Helper()
	var r contract.DNSRecordsResult
	d.must("dns.records", contract.DNSRecordsParams{Zone: zone, Name: name, Type: kind}, &r)
	return r.Records
}

func (d domain) expect(name, kind string, values ...string) {
	d.t.Helper()
	got := []string{}
	for _, r := range d.holds(name, kind) {
		got = append(got, r.Value)
	}
	slices.Sort(got)
	slices.Sort(values)
	if !slices.Equal(got, values) {
		d.t.Fatalf("%s %s holds %q instead of %q", name, kind, got, values)
	}
}

func txt(value string) contract.DNSRecordParams {
	return contract.DNSRecordParams{Record: contract.DNSRecord{Zone: zone, Name: challenge, Type: "TXT", Value: value}}
}

func byID(id string) contract.DNSRecordParams {
	return contract.DNSRecordParams{Record: contract.DNSRecord{Zone: zone, ID: id}}
}

func TestHetznerDNS(t *testing.T) {
	t.Parallel()
	path := build(t, "flui-provider-hetzner", nil)
	try := func(name string, f func(domain, *testing.T)) {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(openDomain(t, path), t) })
	}

	try("two challenges on one name", func(d domain, t *testing.T) {
		var one, two contract.DNSRecord
		labels := contract.Labels{"managed-by": "flui-cloud"}
		first := txt("first")
		first.Record.Labels = labels
		d.must("dns.create", first, &one)
		d.must("dns.create", txt("second"), &two)
		if one.Value != `"first"` || one.ID != challenge+`/TXT:"first"` || one.TTL != 300 || !maps.Equal(one.Labels, labels) || !maps.Equal(two.Labels, labels) {
			t.Fatalf("%+v %+v", one, two)
		}
		d.expect(challenge, "TXT", `"first"`, `"second"`)
		writes := d.account.Writes.Load()
		d.must("dns.create", txt("first"), &one)
		d.must("dns.create", txt(`"second"`), &two)
		if d.account.Writes.Load() != writes {
			t.Fatal("a repeated write changed something")
		}
		d.must("dns.delete", byID(one.ID), nil)
		d.must("dns.delete", byID(one.ID), nil)
		d.expect(challenge, "TXT", `"second"`)
		// Flui names a TXT record by the value it asked for, without quotes.
		d.must("dns.delete", byID(challenge+"/TXT:second"), nil)
		d.expect(challenge, "TXT")
		d.must("dns.delete", byID(two.ID), nil)
	})
	try("writers at the same moment", func(d domain, t *testing.T) {
		all := []string{"a", "b", "c", "d", "e"}
		together := func(method string, params func(string) contract.DNSRecordParams, values []string) {
			var running sync.WaitGroup
			for _, v := range values {
				running.Go(func() {
					if err := d.call(method, params(v), nil); err != nil {
						t.Errorf("%s %s: %v", method, v, err)
					}
				})
			}
			running.Wait()
		}
		together("dns.create", txt, all)
		d.expect(challenge, "TXT", `"a"`, `"b"`, `"c"`, `"d"`, `"e"`)
		together("dns.delete", func(v string) contract.DNSRecordParams { return byID(challenge + `/TXT:"` + v + `"`) }, all[:4])
		d.expect(challenge, "TXT", `"e"`)
		together("dns.create", txt, []string{"f", "f", "f"})
		d.expect(challenge, "TXT", `"e"`, `"f"`)
	})
	try("a name set to several addresses", func(d domain, t *testing.T) {
		set := contract.SetDNSParams{Zone: zone, Name: "@", Type: "A", Values: []string{"203.0.113.11", "203.0.113.12", "203.0.113.12"}, TTL: 60,
			Labels: contract.Labels{"managed-by": "flui-cloud"}}
		var r contract.DNSRecordsResult
		d.must("dns.set", set, &r)
		if len(r.Records) != 2 || r.Records[0].TTL != 60 || !maps.Equal(r.Records[0].Labels, set.Labels) {
			t.Fatalf("%+v", r)
		}
		d.expect("@", "A", "203.0.113.11", "203.0.113.12")
		writes := d.account.Writes.Load()
		d.must("dns.set", set, &r)
		if d.account.Writes.Load() != writes {
			t.Fatal("a repeated write changed something")
		}
		set.Name, set.Values = "*.apps", []string{"203.0.113.20"}
		d.must("dns.set", set, &r)
		d.expect("*.apps", "A", "203.0.113.20")
		set.Values = nil
		if err := d.call("dns.set", set, &r); !protocol.Is(err, protocol.InvalidRequest) {
			t.Fatalf("no value answered %v", err)
		}
	})
	try("an update keeps the other values", func(d domain, t *testing.T) {
		var r contract.DNSRecord
		change := contract.DNSRecordParams{Record: contract.DNSRecord{ID: "@/A:203.0.113.10", Zone: zone, Name: "@", Type: "A", Value: "203.0.113.30"}}
		for range 2 {
			d.must("dns.update", change, &r)
			d.expect("@", "A", "203.0.113.11", "203.0.113.30")
		}
		if r.ID != "@/A:203.0.113.30" || r.TTL != 300 {
			t.Fatalf("%+v", r)
		}
		change.Record.ID, change.Record.TTL = r.ID, 120
		d.must("dns.update", change, &r)
		if r.TTL != 120 {
			t.Fatalf("%+v", r)
		}
		d.must("dns.update", contract.DNSRecordParams{Record: contract.DNSRecord{ID: "www/CNAME:example.test.", Zone: zone, Name: "www", Type: "CNAME", Value: "other.test."}}, &r)
		d.expect("www", "CNAME", "other.test.")
		d.must("dns.update", contract.DNSRecordParams{Record: contract.DNSRecord{ID: "www/CNAME:other.test.", Zone: zone, Name: "www", Type: "A", Value: "203.0.113.40"}}, &r)
		d.expect("www", "CNAME")
		d.expect("www", "A", "203.0.113.40")
		d.must("dns.update", contract.DNSRecordParams{Record: contract.DNSRecord{ID: "www/A:203.0.113.40", Zone: zone, Name: "web", Type: "A", Value: "203.0.113.40"}}, &r)
		d.expect("www", "A")
		d.expect("web", "A", "203.0.113.40")
	})
	try("a long TXT value", func(d domain, t *testing.T) {
		long := strings.Repeat("k", 300) + ` "x"`
		var r contract.DNSRecord
		d.must("dns.create", txt(long), &r)
		if want := `"` + long[:255] + `" "` + strings.Repeat("k", 45) + ` \"x\""`; r.Value != want {
			t.Fatalf("%q", r.Value)
		}
		writes := d.account.Writes.Load()
		d.must("dns.create", txt(r.Value), &r)
		if d.account.Writes.Load() != writes {
			t.Fatal("the stored form was written again")
		}
		d.must("dns.delete", txtID(long), nil)
		d.expect(challenge, "TXT")
	})
	try("a domain that is not there", func(d domain, t *testing.T) {
		p := txt("x")
		p.Record.Zone = "elsewhere.test"
		set := contract.SetDNSParams{Zone: p.Record.Zone, Name: "@", Type: "A", Values: []string{"203.0.113.1"}}
		for method, params := range map[string]any{"dns.create": p, "dns.set": set} {
			if err := d.call(method, params, nil); !protocol.Is(err, protocol.NotFound) || !strings.Contains(err.Error(), "elsewhere.test") {
				t.Errorf("%s: %v", method, err)
			}
		}
		p.Record.ID = "@/A:203.0.113.1"
		d.must("dns.delete", p, nil)
	})
	try("what is refused", func(d domain, t *testing.T) {
		for _, bad := range []contract.DNSRecord{{Zone: zone, Name: "../x", Type: "A", Value: "1"}, {Zone: zone, Name: "..", Type: "A", Value: "1"},
			{Zone: zone, Name: "a", Type: "a/b", Value: "1"}, {Zone: zone, Name: "a", Type: "A"}, {Name: "a", Type: "A", Value: "1"}} {
			if err := d.call("dns.create", contract.DNSRecordParams{Record: bad}, nil); !protocol.Is(err, protocol.InvalidRequest) {
				t.Errorf("%+v: %v", bad, err)
			}
		}
		if err := d.call("dns.delete", byID("nothing"), nil); !protocol.Is(err, protocol.InvalidRequest) {
			t.Errorf("a wrong id: %v", err)
		}
		if err := d.call("dns.create", contract.DNSRecordParams{Record: contract.DNSRecord{Zone: zone, Name: "a", Type: "A", Value: "203.0.113.1", TTL: 5}}, nil); !protocol.Is(err, protocol.InvalidRequest) {
			t.Errorf("too short a TTL: %v", err)
		}
	})
	try("a change Hetzner could not make", func(d domain, t *testing.T) {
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

func txtID(value string) contract.DNSRecordParams { return byID(challenge + "/TXT:" + value) }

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

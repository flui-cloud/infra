package conformance

import (
	"net/http"
	"strings"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakevultr"
	"github.com/flui-cloud/infra/protocol"
)

type vultrDomain struct {
	domain
	cloud *fakevultr.Cloud
}

func openVultr(t *testing.T, path string) vultrDomain {
	t.Helper()
	cloud, c := vultrAccount(t)
	p, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Kill)
	return vultrDomain{domain{t, p, c, cloud.Writes, false, true}, cloud}
}

func TestVultrDNS(t *testing.T) {
	t.Parallel()
	path := build(t, "flui-provider-vultr", hastyVultr)
	writesDNS(t, func(t *testing.T) domain { return openVultr(t, path).domain })
	try := func(name string, f func(vultrDomain, *testing.T)) {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(openVultr(t, path), t) })
	}

	try("values Vultr keeps in its own way", func(d vultrDomain, t *testing.T) {
		d.dotted()
		for _, r := range []contract.DNSRecordParams{record("q", "TXT", `say "x"`), record("mail", "MX", "mail.example.test.")} {
			if err := d.call("dns.create", r, nil); !protocol.Is(err, protocol.InvalidRequest) {
				t.Errorf("%+v: %v", r, err)
			}
		}
	})
	try("another time for several values", func(d vultrDomain, t *testing.T) {
		var r contract.DNSRecordsResult
		set := contract.SetDNSParams{Zone: zone, Name: "@", Type: "A", Values: []string{"203.0.113.11", "203.0.113.12", "203.0.113.13"}, TTL: 5}
		d.must("dns.set", set, &r)
		d.expect("@", "A", set.Values...)
		for _, one := range d.holds("@", "A") {
			if one.TTL != 60 {
				t.Errorf("%+v", one)
			}
		}
		writes := d.writes()
		d.must("dns.set", set, &r)
		if d.writes() != writes {
			t.Error("a time Vultr makes longer is written every time")
		}
		set.TTL = 600
		for n := 1; n <= 5; n++ {
			d.cloud.SetFaults(fakevultr.Faults{FailAtWrite: n})
			if err := d.call("dns.set", set, nil); !protocol.Is(err, protocol.Unavailable) {
				t.Errorf("write %d: %v", n, err)
			}
			d.expect("@", "A", set.Values...)
			set.TTL += 60
		}
		// Somebody else changed the name meanwhile: it starts over from all of it.
		d.cloud.SetFaults(fakevultr.Faults{Refused: map[string][]string{"change record": {"The new record's TTL (x) must match the TTL of existing records (y)"}}})
		d.must("dns.set", set, &r)
		d.expect("@", "A", set.Values...)
		d.cloud.SetFaults(fakevultr.Faults{})
		d.must("dns.set", set, &r)
		d.expect("@", "A", set.Values...)
	})
	try("a new value takes the place of the old one", func(d vultrDomain, t *testing.T) {
		d.must("dns.set", contract.SetDNSParams{Zone: zone, Name: "www", Type: "CNAME", Values: []string{"other.test."}}, nil)
		d.expect("www", "CNAME", "other.test.")
		if d.writes() != 1 {
			t.Errorf("%d writes", d.writes())
		}
	})
	try("a name that is already another one", func(d vultrDomain, t *testing.T) {
		err := d.call("dns.create", record("www", "A", "203.0.113.1"), nil)
		if !protocol.Is(err, protocol.InvalidRequest) || !strings.Contains(err.Error(), "CNAME") {
			t.Fatalf("%v", err)
		}
	})
	try("the domains", func(d vultrDomain, t *testing.T) {
		var r contract.DNSZonesResult
		d.must("dns.zones", nil, &r)
		if len(r.Zones) != 1 || r.Zones[0].Name != zone {
			t.Fatalf("%+v", r)
		}
		for _, bad := range []string{"../ssh-keys", "a/b", "a..b"} {
			if err := d.call("dns.records", contract.DNSRecordsParams{Zone: bad}, nil); !protocol.Is(err, protocol.InvalidRequest) {
				t.Errorf("%s: %v", bad, err)
			}
		}
		d.lists("@/A:203.0.113.10", "@/A:203.0.113.11", "@/NS:ns1.vultr.com.", "@/NS:ns2.vultr.com.", "www/CNAME:example.test.")
	})
}

func TestVultrWritesDNSOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	once{method: "dns.create", params: txt("x"), provider: func() http.Handler { return fakevultr.New() },
		connection: &protocol.Connection{ID: "c", Secrets: map[string]string{"token": fakevultr.Token}},
		chosen:     func(r *http.Request, _ string) bool { return r.Method == http.MethodPost },
		answers: map[string]http.HandlerFunc{"no answer": cut, "a failure": saying(500, j, `{"error":"Internal","status":500}`), "a broken gateway": saying(502, "text/html", "<html>"),
			"refused for good": saying(400, j, `{"error":"Invalid data","status":400}`)},
	}.try(t, build(t, "flui-provider-vultr", hastyVultr))
}

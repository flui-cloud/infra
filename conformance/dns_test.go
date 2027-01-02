package conformance

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// zone is the domain every simulator holds, with two addresses of its own and
// www as another name for it.
const zone, challenge = "example.test", "_acme-challenge"

type domain struct {
	t       *testing.T
	process *Process
	c       *protocol.Connection
	// writes is how many changes the provider has made.
	writes func() int
	// labels says that the provider keeps them with a record.
	labels bool
	// unquoted says that the provider keeps no double quotes inside a value.
	unquoted bool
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

func record(name, kind, value string) contract.DNSRecordParams {
	return contract.DNSRecordParams{Record: contract.DNSRecord{Zone: zone, Name: name, Type: kind, Value: value}}
}

func byID(id string) contract.DNSRecordParams {
	return contract.DNSRecordParams{Record: contract.DNSRecord{Zone: zone, ID: id}}
}

func txtID(value string) contract.DNSRecordParams { return byID(challenge + "/TXT:" + value) }

// writesDNS checks what Flui and the certificates ask of every provider that
// keeps domains. open makes an account of its own for each case.
func writesDNS(t *testing.T, open func(*testing.T) domain) {
	try := func(name string, f func(domain, *testing.T)) {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(open(t), t) })
	}

	try("two challenges on one name", func(d domain, t *testing.T) {
		var one, two contract.DNSRecord
		labels := contract.Labels{"managed-by": "flui-cloud"}
		first := txt("first")
		first.Record.Labels = labels
		if !d.labels {
			labels = nil
		}
		d.must("dns.create", first, &one)
		d.must("dns.create", txt("second"), &two)
		if one.Value != `"first"` || one.ID != challenge+`/TXT:"first"` || one.TTL != 300 || !maps.Equal(one.Labels, labels) || !maps.Equal(two.Labels, labels) {
			t.Fatalf("%+v %+v", one, two)
		}
		d.expect(challenge, "TXT", `"first"`, `"second"`)
		writes := d.writes()
		d.must("dns.create", txt("first"), &one)
		d.must("dns.create", txt(`"second"`), &two)
		if d.writes() != writes {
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
		if len(r.Records) != 2 || r.Records[0].TTL != 60 || d.labels && !maps.Equal(r.Records[0].Labels, set.Labels) {
			t.Fatalf("%+v", r)
		}
		d.expect("@", "A", "203.0.113.11", "203.0.113.12")
		writes := d.writes()
		d.must("dns.set", set, &r)
		if d.writes() != writes {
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
		long, end := strings.Repeat("k", 300)+` "x"`, ` \"x\"`
		if d.unquoted {
			long, end = strings.Repeat("k", 300)+" x", " x"
		}
		var r contract.DNSRecord
		d.must("dns.create", txt(long), &r)
		if want := `"` + long[:255] + `" "` + strings.Repeat("k", 45) + end + `"`; r.Value != want {
			t.Fatalf("%q", r.Value)
		}
		writes := d.writes()
		d.must("dns.create", txt(r.Value), &r)
		if d.writes() != writes {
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
	})
}

// keeps checks the domains the account lists, and that the ones only its own
// networks see and the ones it holds twice are not written to.
func (d domain) keeps(want []string, hidden, twice string) {
	d.t.Helper()
	var r contract.DNSZonesResult
	d.must("dns.zones", nil, &r)
	names := []string{}
	for _, z := range r.Zones {
		names = append(names, z.ID+" "+z.Name)
	}
	if !slices.Equal(names, want) {
		d.t.Fatal(names)
	}
	for name, code := range map[string]protocol.Code{hidden: protocol.NotFound, twice: protocol.Conflict} {
		p := txt("x")
		p.Record.Zone = name
		if name == "" {
			continue
		}
		if err := d.call("dns.create", p, nil); !protocol.Is(err, code) {
			d.t.Errorf("%s: %v", name, err)
		}
	}
}

// lists checks every record of the domain.
func (d domain) lists(want ...string) {
	d.t.Helper()
	got := []string{}
	for _, r := range d.holds("", "") {
		got = append(got, r.ID)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		d.t.Fatalf("%q", got)
	}
}

// dotted checks the types whose value is a name, which can be written in many
// ways and is kept in one.
func (d domain) dotted() {
	d.t.Helper()
	for name, r := range map[string][3]string{"mail": {"MX", "10 Mail.example.test", "10 mail.example.test."}, "_sip._tcp": {"SRV", "5 1 5060 sip.example.test.", "5 1 5060 sip.example.test."},
		"v6": {"AAAA", "2001:DB8:0::1", "2001:db8::1"}, "Alias": {"CNAME", "example.test", "example.test."}} {
		var made contract.DNSRecord
		d.must("dns.create", record(name, r[0], r[1]), &made)
		if low := strings.ToLower(name); made.Value != r[2] || made.ID != low+"/"+r[0]+":"+r[2] {
			d.t.Errorf("%+v", made)
		}
		writes := d.writes()
		d.must("dns.create", record(name, r[0], r[1]), nil)
		if d.writes() != writes {
			d.t.Errorf("%s was written twice", name)
		}
		d.must("dns.delete", byID(name+"/"+r[0]+":"+r[1]), nil)
		d.expect(strings.ToLower(name), r[0])
	}
}

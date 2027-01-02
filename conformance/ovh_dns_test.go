package conformance

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/protocol"
)

type ovhDomain struct {
	domain
	cloud *fakeopenstack.Cloud
}

func domainKey() *protocol.Connection {
	return &protocol.Connection{ID: "c", Settings: map[string]string{"applicationKey": fakeopenstack.ApplicationKey},
		Secrets: map[string]string{"applicationSecret": fakeopenstack.ApplicationSecret, "consumerKey": fakeopenstack.ConsumerKey}}
}

func openOVH(t *testing.T, path string) ovhDomain {
	t.Helper()
	cloud, account := openstackAccount(t)
	p, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Kill)
	c := domainKey()
	c.Settings["address"] = strings.TrimSuffix(account.Settings["authUrl"], "/v3")
	return ovhDomain{domain{t, p, c, cloud.Writes, false, true}, cloud}
}

func (d ovhDomain) online(name, kind string, values ...string) {
	d.t.Helper()
	got := d.cloud.Online(name, kind)
	slices.Sort(got)
	if !slices.Equal(got, values) {
		d.t.Fatalf("online are %q", got)
	}
}

func TestOVHDNS(t *testing.T) {
	t.Parallel()
	path := build(t, "flui-provider-ovh", hurried)
	writesDNS(t, func(t *testing.T) domain { return openOVH(t, path).domain })
	try := func(name string, f func(ovhDomain, *testing.T)) {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(openOVH(t, path), t) })
	}

	try("the domains and every record", func(d ovhDomain, t *testing.T) {
		d.keeps([]string{zone + " " + zone}, "", "")
		d.must("dns.create", record("*.apps", "A", "203.0.113.20"), nil)
		d.lists("*.apps/A:203.0.113.20", "@/A:203.0.113.10", "@/A:203.0.113.11", "@/NS:dns10.ovh.net.", "@/NS:ns10.ovh.net.", "www/CNAME:example.test.")
		d.dotted()
	})
	try("what is written goes online", func(d ovhDomain, t *testing.T) {
		d.must("dns.create", txt("x"), nil)
		d.online(challenge, "TXT", "x")
		d.must("dns.set", contract.SetDNSParams{Zone: zone, Name: "@", Type: "A", Values: []string{"203.0.113.12"}}, nil)
		d.online("", "A", "203.0.113.12")
		d.must("dns.delete", txtID("x"), nil)
		d.online(challenge, "TXT")
	})
	try("what stayed offline goes online later", func(d ovhDomain, t *testing.T) {
		d.cloud.Domains.StayOffline = 3
		if err := d.call("dns.create", txt("x"), nil); !protocol.Is(err, protocol.Unavailable) || !strings.Contains(err.Error(), "online") {
			t.Fatalf("%v", err)
		}
		d.online(challenge, "TXT")
		writes := d.writes()
		// Flui may have started the module again in between.
		p, err := Start(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Kill)
		d.process = p
		d.must("dns.create", txt("x"), nil)
		d.online(challenge, "TXT", "x")
		if d.writes() != writes {
			t.Error("the record was written again")
		}
	})
	try("a new value takes the place of the old one", func(d ovhDomain, t *testing.T) {
		d.must("dns.set", contract.SetDNSParams{Zone: zone, Name: "www", Type: "CNAME", Values: []string{"other.test."}}, nil)
		d.expect("www", "CNAME", "other.test.")
		if d.writes() != 1 {
			t.Errorf("%d writes", d.writes())
		}
	})
	try("what OVHcloud writes in its own way", func(d ovhDomain, t *testing.T) {
		for _, r := range []fakeopenstack.Record{{FieldType: "SPF", Target: `"v=spf1 include:mx.ovh.com ~all"`}, {FieldType: "DKIM", SubDomain: "k._domainkey", Target: "v=DKIM1; p=" + strings.Repeat("k", 300)},
			{FieldType: "CNAME", SubDomain: "near", Target: "shop"}, {FieldType: "A", SubDomain: "twice", Target: "203.0.113.9"}, {FieldType: "A", SubDomain: "twice", Target: "203.0.113.9"}} {
			d.cloud.AddRecord(r)
		}
		d.expect("@", "TXT", `"v=spf1 include:mx.ovh.com ~all"`)
		d.expect("k._domainkey", "TXT", `"v=DKIM1; p=`+strings.Repeat("k", 244)+`" "`+strings.Repeat("k", 56)+`"`)
		d.expect("near", "CNAME", "shop.example.test.")
		d.expect("twice", "A", "203.0.113.9")
		if r := d.holds("near", "CNAME")[0]; r.TTL != 3600 {
			t.Errorf("%+v", r)
		}
		d.must("dns.create", record("@", "TXT", "hello"), nil)
		d.online("", "SPF", `"v=spf1 include:mx.ovh.com ~all"`)
		d.online("", "TXT", "hello")
		d.must("dns.delete", byID("twice/A:203.0.113.9"), nil)
		d.online("twice", "A")
		if err := d.call("dns.create", record("q", "TXT", `say "x"`), nil); !protocol.Is(err, protocol.InvalidRequest) {
			t.Errorf("%v", err)
		}
	})
	try("a key that may write and not put online", func(d ovhDomain, t *testing.T) {
		d.cloud.Domains.Denied = []string{"refresh"}
		if err := d.call("dns.create", txt("x"), nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "refresh") {
			t.Fatalf("%v", err)
		}
		d.expect(challenge, "TXT")
		set := contract.SetDNSParams{Zone: zone, Name: "@", Type: "A", Values: []string{"203.0.113.12"}, TTL: 600}
		if err := d.call("dns.set", set, nil); !protocol.Is(err, protocol.PermissionDenied) {
			t.Fatalf("%v", err)
		}
		d.expect("@", "A", "203.0.113.10", "203.0.113.11")
		if r := d.holds("@", "A")[0]; r.TTL != 300 {
			t.Errorf("%+v", r)
		}
	})
	try("a key that opens nothing, or too little", func(d ovhDomain, t *testing.T) {
		d.cloud.Domains.Denied = []string{http.MethodPost}
		if err := d.call("dns.create", txt("x"), nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "rights") {
			t.Errorf("%v", err)
		}
		for _, key := range []string{"applicationSecret", "consumerKey"} {
			d.c = domainKeyAt(d.c.Settings["address"])
			d.c.Secrets[key] = "another"
			if err := d.call("dns.zones", nil, nil); !protocol.Is(err, protocol.InvalidCredentials) {
				t.Errorf("%s: %v", key, err)
			}
			delete(d.c.Secrets, key)
			if err := d.call("dns.zones", nil, nil); !protocol.Is(err, protocol.InvalidRequest) {
				t.Errorf("without %s: %v", key, err)
			}
		}
	})
}

func domainKeyAt(address string) *protocol.Connection {
	c := domainKey()
	c.Settings["address"] = address
	return c
}

func TestOVHWritesDNSOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	once{method: "dns.create", params: txt("x"), provider: func() http.Handler { return fakeopenstack.New() }, connection: domainKey(),
		chosen: func(r *http.Request, _ string) bool {
			return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/record")
		},
		answers: map[string]http.HandlerFunc{"no answer": cut, "a failure": saying(500, j, `{"class":"Server::InternalServerError","message":"x"}`), "a broken gateway": saying(502, "text/html", "<html>"),
			"refused for good": saying(400, j, `{"class":"Client::BadRequest","message":"x"}`)},
	}.try(t, build(t, "flui-provider-ovh", hurried))
}

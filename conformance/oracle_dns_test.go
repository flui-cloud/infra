package conformance

import (
	"net/http"
	"strings"
	"testing"

	"github.com/flui-cloud/infra/internal/fakeoracle"
	"github.com/flui-cloud/infra/protocol"
)

type oracleDomain struct {
	domain
	cloud *fakeoracle.Cloud
}

func openOracle(t *testing.T, path string) oracleDomain {
	t.Helper()
	cloud, c := oracleAccount(t)
	p, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Kill)
	return oracleDomain{domain{t, p, c, cloud.Writes, false, false}, cloud}
}

func TestOracleDNS(t *testing.T) {
	t.Parallel()
	path := build(t, "flui-provider-oracle", hastyOracle)
	writesDNS(t, func(t *testing.T) domain { return openOracle(t, path).domain })
	try := func(name string, f func(oracleDomain, *testing.T)) {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(openOracle(t, path), t) })
	}

	try("the public domains written here only", func(d oracleDomain, t *testing.T) {
		d.keeps([]string{"ocid1.dns-zone.oc1..aaaaexample " + zone}, fakeoracle.Hidden, "")
		p := txt("x")
		p.Record.Zone = fakeoracle.Copied
		if err := d.call("dns.create", p, nil); !protocol.Is(err, protocol.NotFound) {
			t.Errorf("%v", err)
		}
	})
	try("every record, over many pages", func(d oracleDomain, t *testing.T) {
		d.must("dns.create", record("*.apps", "A", "203.0.113.20"), nil)
		d.lists("*.apps/A:203.0.113.20", "@/A:203.0.113.10", "@/A:203.0.113.11", "@/NS:ns1.p201.dns.oraclecloud.net.", "www/CNAME:example.test.")
		d.expect("@", "", "203.0.113.10", "203.0.113.11", "ns1.p201.dns.oraclecloud.net.")
	})
	try("names up to their last dot", func(d oracleDomain, t *testing.T) { d.dotted() })
	try("a name that is already another one", func(d oracleDomain, t *testing.T) {
		if err := d.call("dns.create", record("www", "A", "203.0.113.1"), nil); !protocol.Is(err, protocol.InvalidRequest) || !strings.Contains(err.Error(), "CNAME") {
			t.Fatalf("%v", err)
		}
	})
	try("a user without the policy", func(d oracleDomain, t *testing.T) {
		d.cloud.SetFaults(fakeoracle.Faults{NoDeleting: true})
		d.must("dns.zones", nil, nil)
		if err := d.call("dns.create", txt("x"), nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "dns-records") {
			t.Fatalf("%v", err)
		}
		d.cloud.SetFaults(fakeoracle.Faults{Blind: true})
		if err := d.call("dns.zones", nil, nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "dns-zones") {
			t.Fatalf("%v", err)
		}
	})
}

func TestOracleWritesDNSOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	said := func(status int, code string) http.HandlerFunc {
		return saying(status, j, `{"code":"`+code+`","message":"x"}`)
	}
	once{method: "dns.create", params: txt("x"), provider: func() http.Handler { return fakeoracle.New() }, connection: opening(fakeoracle.New()),
		chosen: func(r *http.Request, _ string) bool { return r.Method == http.MethodPatch },
		answers: map[string]http.HandlerFunc{"no answer": cut, "a failure": said(500, "InternalServerError"),
			"a broken gateway": saying(502, "text/html", "<html>"), "refused for good": said(400, "InvalidParameter")},
	}.try(t, build(t, "flui-provider-oracle", hastyOracle))
}

package conformance

import (
	"net/http"
	"strings"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeazure"
	"github.com/flui-cloud/infra/protocol"
)

type azureDomain struct {
	domain
	cloud *fakeazure.Cloud
}

func openAzure(t *testing.T, path string) azureDomain {
	t.Helper()
	cloud := fakeazure.New()
	p, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Kill)
	return azureDomain{domain{t, p, azureAccount(t, cloud), cloud.Writes, false, false}, cloud}
}

func TestAzureDNS(t *testing.T) {
	t.Parallel()
	path := build(t, "flui-provider-azure", hastyAzure)
	writesDNS(t, func(t *testing.T) domain { return openAzure(t, path).domain })
	try := func(name string, f func(azureDomain, *testing.T)) {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(openAzure(t, path), t) })
	}
	all := []string{"domains/" + zone + " " + zone, "Other/" + fakeazure.Twice + " " + fakeazure.Twice, "domains/" + fakeazure.Twice + " " + fakeazure.Twice}

	try("the public domains only", func(d azureDomain, t *testing.T) { d.keeps(all, fakeazure.Hidden, fakeazure.Twice) })
	try("every record, over many pages", func(d azureDomain, t *testing.T) {
		d.must("dns.create", record("*.apps", "A", "203.0.113.20"), nil)
		d.lists("*.apps/A:203.0.113.20", "@/A:203.0.113.10", "@/A:203.0.113.11", "@/NS:ns1-01.azure-dns.com.", "www/CNAME:example.test.")
		d.expect("@", "", "203.0.113.10", "203.0.113.11", "ns1-01.azure-dns.com.")
	})
	try("types kept in their own shape", func(d azureDomain, t *testing.T) {
		d.dotted()
		d.must("dns.create", record("@", "CAA", `0 issue "letsencrypt.org"`), nil)
		d.expect("@", "CAA", `0 issue "letsencrypt.org"`)
		for _, r := range []contract.DNSRecordParams{record("m", "MX", "mail.example.test."), record("s", "SRV", "1 2 sip.example.test."), record("s", "CAA", "letsencrypt.org"), record("s", "TLSA", "1 1 1 aa")} {
			if err := d.call("dns.create", r, nil); !protocol.Is(err, protocol.InvalidRequest) {
				t.Errorf("%+v: %v", r, err)
			}
		}
	})
	try("what a person noted on a record stays", func(d azureDomain, t *testing.T) {
		d.must("dns.create", record("@", "A", "203.0.113.12"), nil)
		if p, _ := d.cloud.Body("put a")["properties"].(map[string]any); p == nil || p["metadata"] == nil {
			t.Fatalf("%+v", p)
		}
	})
	try("what Azure sends elsewhere", func(d azureDomain, t *testing.T) {
		err := d.call("dns.set", contract.SetDNSParams{Zone: zone, Name: "near", Type: "A", Values: []string{"203.0.113.1"}}, nil)
		if !protocol.Is(err, protocol.Conflict) || !strings.Contains(err.Error(), "alias") || d.writes() != 0 {
			t.Errorf("%v", err)
		}
	})
	try("a name that is already another one", func(d azureDomain, t *testing.T) {
		if err := d.call("dns.create", record("www", "A", "203.0.113.1"), nil); !protocol.Is(err, protocol.Conflict) || !strings.Contains(err.Error(), "CNAME") {
			t.Fatalf("%v", err)
		}
	})
	try("a role in one resource group", func(d azureDomain, t *testing.T) {
		d.cloud.SetFaults(fakeazure.Faults{Forbidden: []string{"list domains"}})
		if err := d.call("dns.zones", nil, nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "DNS Zone Contributor") {
			t.Fatalf("%v", err)
		}
		d.c.Settings["resourceGroup"] = fakeazure.Domains
		d.keeps([]string{all[0], all[2]}, fakeazure.Hidden, "")
		d.must("dns.create", txt("x"), nil)
		d.cloud.SetFaults(fakeazure.Faults{Forbidden: []string{"put txt"}})
		if err := d.call("dns.create", txt("y"), nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "DNS Zone Contributor") {
			t.Fatalf("%v", err)
		}
	})
}

func TestAzureWritesDNSOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	said := func(status int, code string) http.HandlerFunc {
		return saying(status, j, `{"error":{"code":"`+code+`","message":"x"}}`)
	}
	once{method: "dns.create", params: txt("x"), provider: func() http.Handler { return fakeazure.New() }, connection: signedIn(),
		chosen: func(r *http.Request, _ string) bool { return r.Method == http.MethodPut },
		answers: map[string]http.HandlerFunc{"no answer": cut, "a failure": said(500, "InternalServerError"),
			"a broken gateway": saying(502, "text/html", "<html>"), "refused for good": said(400, "BadRequest")},
	}.try(t, build(t, "flui-provider-azure", hastyAzure))
}

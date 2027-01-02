package conformance

import (
	"net/http"
	"strings"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeaws"
	"github.com/flui-cloud/infra/protocol"
)

type awsDomain struct {
	domain
	cloud *fakeaws.Cloud
}

func openAWS(t *testing.T, path string) awsDomain {
	t.Helper()
	cloud, c := awsAccount(t)
	p, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Kill)
	return awsDomain{domain{t, p, c, cloud.Writes, false, false}, cloud}
}

func TestAWSDNS(t *testing.T) {
	t.Parallel()
	path := build(t, "flui-provider-aws", hastyAWS)
	writesDNS(t, func(t *testing.T) domain { return openAWS(t, path).domain })
	try := func(name string, f func(awsDomain, *testing.T)) {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(openAWS(t, path), t) })
	}

	try("the public domains only", func(d awsDomain, t *testing.T) {
		d.keeps([]string{"Z1 " + fakeaws.Zone, "Z4 " + fakeaws.Twice, "Z5 " + fakeaws.Twice}, fakeaws.Hidden, fakeaws.Twice)
	})
	try("every record, over many pages", func(d awsDomain, t *testing.T) {
		d.must("dns.create", record("*.apps", "A", "203.0.113.20"), nil)
		d.must("dns.create", record("apps", "A", "203.0.113.21"), nil)
		d.lists("*.apps/A:203.0.113.20", "@/A:203.0.113.10", "@/A:203.0.113.11", "@/NS:ns-1.awsdns-01.org.", "apps/A:203.0.113.21", "near/A:203.0.113.50",
			"shop/A:shop.elb.amazonaws.com.", "www/CNAME:example.test.")
		d.expect("@", "", "203.0.113.10", "203.0.113.11", "ns-1.awsdns-01.org.")
	})
	try("what Route 53 sends elsewhere", func(d awsDomain, t *testing.T) {
		for _, name := range []string{"shop", "near"} {
			if err := d.call("dns.set", contract.SetDNSParams{Zone: zone, Name: name, Type: "A", Values: []string{"203.0.113.1"}}, nil); !protocol.Is(err, protocol.Conflict) || !strings.Contains(err.Error(), "alias") {
				t.Errorf("%s: %v", name, err)
			}
		}
		if d.writes() != 0 {
			t.Fatal("it was written to")
		}
	})
	try("a name that is already another one", func(d awsDomain, t *testing.T) {
		err := d.call("dns.create", record("www", "A", "203.0.113.1"), nil)
		if !protocol.Is(err, protocol.InvalidRequest) || !strings.Contains(err.Error(), "conflicts with other records") {
			t.Fatalf("%v", err)
		}
	})
	try("calls that come too soon", func(d awsDomain, t *testing.T) {
		d.cloud.SetFaults(fakeaws.Faults{Hurried: 3})
		d.must("dns.create", txt("x"), nil)
		d.expect(challenge, "TXT", `"x"`)
		if d.writes() != 1 {
			t.Fatal("it was written more than once")
		}
	})
	try("a domain written in another way", func(d awsDomain, t *testing.T) {
		p := txt("x")
		p.Record.Zone = "Example.Test."
		var r contract.DNSRecord
		d.must("dns.create", p, &r)
		if r.Zone != zone || r.Name != challenge {
			t.Fatalf("%+v", r)
		}
		var found contract.DNSRecordsResult
		d.must("dns.records", contract.DNSRecordsParams{Zone: "Example.Test."}, &found)
		for _, one := range found.Records {
			if strings.Contains(one.Name, zone) {
				t.Errorf("%+v", one)
			}
		}
	})
	try("a permission the key does not have", func(d awsDomain, t *testing.T) {
		d.cloud.SetFaults(fakeaws.Faults{Denied: []string{"ChangeResourceRecordSets"}})
		err := d.call("dns.create", txt("x"), nil)
		if e, ok := err.(*protocol.Error); !ok || e.Code != protocol.PermissionDenied || e.Permission != "route53:ChangeResourceRecordSets" {
			t.Fatalf("%v", err)
		}
	})
}

func TestAWSWritesDNSOnce(t *testing.T) {
	t.Parallel()
	const x = "text/xml"
	wrong := func(code string) string {
		return "<ErrorResponse><Error><Code>" + code + "</Code><Message>x</Message></Error></ErrorResponse>"
	}
	once{method: "dns.create", params: txt("x"), provider: func() http.Handler { return fakeaws.New() },
		connection: &protocol.Connection{ID: "c", Secrets: map[string]string{"secretAccessKey": fakeaws.Secret}, Settings: map[string]string{"accessKeyId": fakeaws.KeyID}},
		chosen:     func(r *http.Request, _ string) bool { return r.Method == http.MethodPost },
		answers: map[string]http.HandlerFunc{
			"no answer": cut, "a failure": saying(500, x, wrong("InternalFailure")), "a broken gateway": saying(502, "text/html", "<html>"),
			"refused for good": saying(400, x, wrong("InvalidInput")),
		}}.try(t, build(t, "flui-provider-aws", hastyAWS))
}

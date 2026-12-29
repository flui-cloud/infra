package conformance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakevultr"
	"github.com/flui-cloud/infra/protocol"
)

type vultrWorld struct{ *fakevultr.Cloud }

func (w vultrWorld) SetFaults(f Faults) {
	w.Cloud.SetFaults(fakevultr.Faults{HangAtWrite: f.HangAtWrite, FailAtWrite: f.FailAtWrite, Hidden: f.Hidden, Ready: 10 * time.Millisecond})
}

// hastyVultr makes the module wait milliseconds where Vultr needs seconds.
var hastyVultr = map[string]string{"paceText": "10ms", "settleText": "400ms"}

func vultrAccount(t *testing.T) (*fakevultr.Cloud, *protocol.Connection) {
	c := fakevultr.New()
	server := httptest.NewServer(c)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	return c, &protocol.Connection{ID: "c1", Secrets: map[string]string{"token": fakevultr.Token}, Settings: map[string]string{"address": server.URL}}
}

var (
	web = contract.Rule{Description: "web", Direction: "in", Protocol: "tcp", Port: "443", Peers: []string{"0.0.0.0/0", "::/0"}}
	ssh = contract.Rule{Description: "ssh", Direction: "in", Protocol: "tcp", Port: "22", Peers: []string{"198.51.100.7/32"}}
	out = contract.Rule{Description: "out", Direction: "out", Protocol: "tcp", Peers: []string{"0.0.0.0/0", "::/0"}}

	vultrNetwork = contract.CreateNetworkParams{Name: "net-1", Range: "10.0.0.0/16", Location: "ams",
		Subnets: []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "ams"}}, Labels: contract.Labels{"flui-cluster-id": "c 1/é]"}}
	vultrFirewall = contract.CreateFirewallParams{Name: "fw-1", Rules: []contract.Rule{ssh, web, out}}
	vultrServer   = contract.CreateServerParams{Name: "node-1", Machine: "vc2-1c-1gb", Location: "ams", Image: contract.Image{OS: "ubuntu", Version: "24.04"},
		SSHKeys: []contract.ServerKey{{Name: "flui-abc", PublicKey: "ssh-ed25519 AAAAC3Nza flui"}}, Labels: contract.Labels{"flui-cluster-id": "c1"},
		Bootstrap: &contract.Bootstrap{Script: "#!/bin/bash\necho hello\n"},
		Volumes:   []contract.VolumeToCreate{{Role: "shared", Name: "node-1-shared", SizeGb: 20}, {Role: "data", Name: "node-1-data", SizeGb: 10}}}
)

func TestVultr(t *testing.T) {
	t.Parallel()
	Run(t, Subject{
		Path: build(t, "flui-provider-vultr", hastyVultr), Hidden: 150 * time.Millisecond, Secrets: []string{fakevultr.Token},
		New: func(t *testing.T) (World, *protocol.Connection) {
			c, conn := vultrAccount(t)
			return vultrWorld{c}, conn
		},
		Creations: []Creation{
			{Method: "servers.create", Named: true, Things: 3, Params: vultrServer},
			{Method: "networks.create", Named: true, Things: 1, Params: vultrNetwork},
			{Method: "firewalls.create", Named: true, Things: 1, Params: vultrFirewall, Usable: func(value json.RawMessage) bool {
				var f contract.Firewall
				return json.Unmarshal(value, &f) == nil && len(f.Rules) == 2 && len(f.Rules[0].Peers)+len(f.Rules[1].Peers) == 3
			}},
		},
	})
}

func TestVultrIsAskedOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	path := build(t, "flui-provider-vultr", hastyVultr)
	c := &protocol.Connection{ID: "c", Secrets: map[string]string{"token": fakevultr.Token}}
	answers := map[string]http.HandlerFunc{"no answer": cut, "too many calls": saying(429, j, `{"error":"Rate limit reached","status":429}`),
		"a failure": saying(500, j, `{"error":"Internal","status":500}`), "a broken gateway": saying(502, "text/html", "<html>")}
	fresh := func() http.Handler { return fakevultr.New() }
	once{method: "connection.check", provider: fresh, chosen: every, connection: c, answers: answers}.try(t, path)
	for method, one := range map[string]struct {
		params any
		path   string
	}{"servers.create": {vultrServer, "/v2/instances"}, "networks.create": {vultrNetwork, "/v2/vpcs"}, "firewalls.create": {vultrFirewall, "/v2/firewalls"}} {
		once{method: method, params: one.params, making: true, provider: fresh, connection: c, answers: answers,
			chosen: func(r *http.Request, _ string) bool { return r.Method == http.MethodPost && r.URL.Path == one.path }}.try(t, path)
	}
}

type vultrCase struct {
	Subject
	t     *testing.T
	cloud *fakevultr.Cloud
	p     *Process
	n     int
}

func (c *vultrCase) must(method string, params, out any) *Outcome {
	c.t.Helper()
	c.n++
	o := c.finish(c.t, c.p, NewRecord(method, home, fmt.Sprintf("key-%d", c.n), params))
	if o.State != contract.Done {
		c.t.Fatalf("%s: %v", method, o.Error)
	}
	if out != nil {
		if err := json.Unmarshal(o.Value, out); err != nil {
			c.t.Fatalf("%v: %s", err, o.Value)
		}
	}
	return o
}

func (c *vultrCase) refused(code protocol.Code, says, method string, params any) {
	c.t.Helper()
	c.n++
	before := len(c.cloud.Things())
	o := c.finish(c.t, c.p, NewRecord(method, home, fmt.Sprintf("key-%d", c.n), params))
	if o.State != contract.Failed || o.Error == nil || o.Error.Code != code || !strings.Contains(o.Error.Message, says) {
		c.t.Fatalf("%s: %s %v", method, o.State, o.Error)
	}
	if len(c.cloud.Things()) != before {
		c.t.Fatalf("%s left something behind: %v", method, c.cloud.Things())
	}
}

func (c *vultrCase) ask(method string, params, out any) error {
	raw, err := c.p.Call(method, c.connection, params, nil, 20*time.Second)
	if err == nil && out != nil {
		err = json.Unmarshal(raw, out)
	}
	return err
}

func (c *vultrCase) told(method string, params, out any) {
	c.t.Helper()
	if err := c.ask(method, params, out); err != nil {
		c.t.Fatalf("%s: %v", method, err)
	}
}

// bare is a server with nothing beside it.
func bare(change func(p *contract.CreateServerParams)) contract.CreateServerParams {
	p := vultrServer
	p.Volumes = nil
	if change != nil {
		change(&p)
	}
	return p
}

func onVultr(t *testing.T) func(name string, f func(t *testing.T, c *vultrCase)) {
	path := build(t, "flui-provider-vultr", hastyVultr)
	return func(name string, f func(t *testing.T, c *vultrCase)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cloud, conn := vultrAccount(t)
			cloud.SetFaults(fakevultr.Faults{Ready: 10 * time.Millisecond})
			s := Subject{Path: path, connection: conn, world: vultrWorld{cloud}}
			f(t, &vultrCase{Subject: s, t: t, cloud: cloud, p: s.start(t)})
		})
	}
}

func ref(r contract.Ref) contract.RefParams { return contract.RefParams{Ref: r} }

func TestVultrReading(t *testing.T) {
	t.Parallel()
	try := onVultr(t)
	try("the account", func(t *testing.T, c *vultrCase) {
		var r contract.ConnectionReport
		c.told("connection.check", nil, &r)
		if r.Account.Fingerprint != "vultr:"+fakevultr.Organization || r.Account.FromCredential || len(r.Unavailable) != 0 || len(r.Locations) != 4 ||
			r.Locations[0].Country != "Netherlands" || r.Locations[3].Country != "XX" {
			t.Fatalf("%+v", r)
		}
		c.cloud.ACL = []string{"provisioning"}
		if c.told("connection.check", nil, &r); !slices.ContainsFunc(r.Unavailable, func(m contract.MissingMethod) bool { return m.Method == "firewalls.create" }) {
			t.Fatalf("%+v", r.Unavailable)
		}
		c.cloud.Blocked = true
		if err := c.ask("connection.check", nil, nil); !protocol.Is(err, protocol.AccessBlocked) || !strings.Contains(err.Error(), "203.0.113.9") {
			t.Fatalf("%v", err)
		}
	})
	try("machines and prices", func(t *testing.T, c *vultrCase) {
		var m contract.MachinesResult
		c.told("catalogue.machines", contract.MachinesParams{Live: true}, &m)
		if len(m.Machines) != 3 {
			t.Fatalf("%+v", m)
		}
		small := m.Machines[0]
		if small.ID != "vc2-1c-1gb" || small.MemoryGb != 1 || small.Disk.Gb != 25 || small.CPU != "shared" || len(small.Offers) != 3 ||
			small.Offers[0].Hourly.Net != "0.007" || small.Offers[0].Monthly.Net != "5" || !*small.Offers[0].Available {
			t.Fatalf("%+v", small)
		}
		if there := small.Offers[2]; there.Location != "sao" || there.Hourly.Net != "0.01" || there.Monthly.Net != "7.5" || *there.Available {
			t.Fatalf("%+v", there)
		}
		if m.Machines[1].Offers[0].Location != "ams" || *m.Machines[1].Offers[0].Available || m.Machines[2].CPU != "dedicated" {
			t.Fatalf("%+v", m.Machines[1:])
		}
		m = contract.MachinesResult{}
		c.told("catalogue.machines", contract.MachinesParams{Location: "fra"}, &m)
		if len(m.Machines) != 2 || len(m.Machines[0].Offers) != 1 || m.Machines[0].Offers[0].Available != nil {
			t.Fatalf("%+v", m)
		}
		for region, want := range map[string]string{"ams": "0.10", "fra": "0.018"} {
			var p contract.PricesResult
			if c.told("catalogue.prices", contract.PricesParams{Location: region}, &p); p.VolumePerGbMonth.Net != want {
				t.Fatalf("%s %+v", region, p)
			}
		}
	})
	try("SSH keys", func(t *testing.T, c *vultrCase) {
		k := contract.EnsureSSHKeyParams{Name: "k", PublicKey: "ssh-ed25519 AAAA one"}
		var r contract.EnsureSSHKeyResult
		if c.told("sshKeys.ensure", k, &r); !r.Created || r.Key.Labels != nil {
			t.Fatalf("%+v", r)
		}
		k.PublicKey = "ssh-ed25519 AAAA another comment"
		if c.told("sshKeys.ensure", k, &r); r.Created || c.cloud.Asked("create key") != 1 {
			t.Fatalf("%+v", r)
		}
		k.PublicKey = "ssh-ed25519 BBBB"
		if err := c.ask("sshKeys.ensure", k, nil); !protocol.Is(err, protocol.Conflict) {
			t.Fatalf("%v", err)
		}
		for range 2 {
			c.told("sshKeys.delete", ref(r.Key.Ref), nil)
		}
		var l contract.SSHKeysResult
		if c.told("sshKeys.list", nil, &l); len(l.Keys) != 0 {
			t.Fatalf("%+v", l)
		}
	})
	try("what is not an id is nowhere", func(t *testing.T, c *vultrCase) {
		for _, method := range []string{"servers.get", "networks.get", "firewalls.get", "volumes.get"} {
			for _, id := range []string{"abc", "../account", "", "00000000-0000-4000-8000-000000000000"} {
				if err := c.ask(method, ref(contract.Ref{ID: id}), nil); !protocol.Is(err, protocol.NotFound) {
					t.Fatalf("%s %q: %v", method, id, err)
				}
			}
		}
	})
	try("an answer that is not JSON is not an empty one", func(t *testing.T, c *vultrCase) {
		s := httptest.NewServer(saying(200, "text/html", "<html>maintenance</html>"))
		defer s.Close()
		c.connection.Settings["address"] = s.URL
		if err := c.ask("servers.list", nil, nil); !protocol.Is(err, protocol.Unavailable) {
			t.Fatalf("%v", err)
		}
	})
	try("a JSON answer that names its characters", func(t *testing.T, c *vultrCase) {
		s := httptest.NewServer(saying(200, "application/json; charset=utf-8", `{"instances":[{"id":"x","label":"n"}],"blocks":[],"meta":{"total":1,"links":{"next":"","prev":""}}}`))
		defer s.Close()
		c.connection.Settings["address"] = s.URL
		var l contract.ServersResult
		if c.told("servers.list", nil, &l); len(l.Servers) != 1 {
			t.Fatalf("%+v", l)
		}
	})
	try("a list cut without saying so", func(t *testing.T, c *vultrCase) {
		s := httptest.NewServer(saying(200, "application/json", `{"instances":[]}`))
		defer s.Close()
		c.connection.Settings["address"] = s.URL
		if err := c.ask("servers.list", nil, nil); !protocol.Is(err, protocol.Unavailable) {
			t.Fatalf("%v", err)
		}
	})
	try("a secret is not sent in the clear", func(t *testing.T, c *vultrCase) {
		c.connection.Settings["address"] = "http://example.com"
		if err := c.ask("connection.check", nil, nil); !protocol.Is(err, protocol.InvalidRequest) {
			t.Fatalf("%v", err)
		}
	})
}

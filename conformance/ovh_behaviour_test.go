package conformance

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/protocol"
)

type ovhCase struct {
	Subject
	t     *testing.T
	cloud *fakeopenstack.Cloud
	p     *Process
	n     int
}

var quick = fakeopenstack.Faults{Ready: 20 * time.Millisecond}

func (c *ovhCase) with(f fakeopenstack.Faults) *ovhCase { c.cloud.SetFaults(f); return c }

// run carries an operation to its end and reads its result into out.
func (c *ovhCase) run(method string, params, out any) *Outcome {
	c.t.Helper()
	c.n++
	o := c.finish(c.t, c.p, NewRecord(method, home, fmt.Sprintf("key-%d", c.n), params))
	if o.State == contract.Done && out != nil {
		if err := json.Unmarshal(o.Value, out); err != nil {
			c.t.Fatalf("%v: %s", err, o.Value)
		}
	}
	return o
}

func (c *ovhCase) must(method string, params, out any) *Outcome {
	c.t.Helper()
	o := c.run(method, params, out)
	if o.State != contract.Done {
		c.t.Fatalf("%s: %v", method, o.Error)
	}
	return o
}

func (c *ovhCase) ask(method string, params, out any) error {
	c.t.Helper()
	raw, err := c.p.Call(method, c.connection, params, nil, 20*time.Second)
	if err == nil && out != nil {
		err = json.Unmarshal(raw, out)
	}
	return err
}

func (c *ovhCase) network(location string) contract.Network {
	c.t.Helper()
	var n contract.Network
	c.must("networks.create", contract.CreateNetworkParams{Name: "net", Range: "10.0.0.0/16", Location: location,
		Subnets: []contract.SubnetParams{{Range: "10.0.1.0/24", Location: location}, {Range: "10.0.2.0/24", Location: location}}}, &n)
	return n
}

func (c *ovhCase) userData() string {
	c.t.Helper()
	raw, err := base64.StdEncoding.DecodeString(c.cloud.Bodies("servers")[0]["user_data"].(string))
	if err != nil {
		c.t.Fatal(err)
	}
	return string(raw)
}

func (c *ovhCase) restarts() int {
	return len(slices.DeleteFunc(slices.Clone(c.cloud.Actions), func(a string) bool { return a != "reboot" }))
}

func TestOVHBehaviour(t *testing.T) {
	path := build(t, "flui-provider-ovh", hurried)
	try := func(name string, f func(t *testing.T, c *ovhCase)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cloud, conn := openstackAccount(t)
			s := Subject{Path: path, connection: conn, world: openstackWorld{cloud}}
			c := &ovhCase{Subject: s, t: t, cloud: cloud, p: s.start(t)}
			f(t, c.with(quick))
		})
	}
	joined := func(c *ovhCase, location string) (contract.CreateServerParams, contract.Network) {
		n := c.network(location)
		p := ovhServer
		p.Location, p.Networks, p.Volumes = location, []contract.ServerNetwork{{Ref: n.Ref}}, nil
		return p, n
	}

	try("a private network is joined after the start", func(t *testing.T, c *ovhCase) {
		p, n := joined(c, "GRA")
		var s contract.Server
		c.must("servers.create", p, &s)
		if s.Status != contract.ServerRunning || s.Machine != "d2-4" || s.Location != "GRA11" || s.Addresses.Public4 != "203.0.113.7" || s.Addresses.Public6 == "" {
			t.Fatalf("%+v", s)
		}
		if len(s.Addresses.Private) != 1 || s.Addresses.Private[0].Network != n.ID {
			t.Fatalf("private addresses: %+v", s.Addresses.Private)
		}
		if made := c.cloud.Bodies("servers")[0]; len(made["networks"].([]any)) != 1 || made["imageRef"] != "i-new" || made["key_name"] != "flui-abc" {
			t.Fatalf("%v", made)
		}
		if got := c.userData(); !strings.HasPrefix(got, "#!/bin/bash\nflui_ovh_wait_for_egress()") || !strings.HasSuffix(got, "fi\necho hello\n") {
			t.Fatalf("first script: %.80q … %q", got, got[len(got)-40:])
		}
		if c.restarts() != 0 {
			t.Fatal("a healthy server was restarted")
		}
	})
	try("the interface waits for the system", func(t *testing.T, c *ovhCase) {
		p, _ := joined(c, "GRA")
		f := quick
		f.Console = []string{"Linux version 6\ncloud-init running 'init-local' at"}
		c.with(f)
		begin := time.Now()
		c.must("servers.create", p, nil)
		if took := time.Since(begin); took < 200*time.Millisecond {
			t.Fatalf("joined after %s, before the system was seen running", took)
		}
	})
	try("a console nobody can read stops nothing", func(t *testing.T, c *ovhCase) {
		p, _ := joined(c, "GRA")
		f := quick
		f.Silent = true
		c.with(f).must("servers.create", p, nil)
		if c.restarts() != 0 || len(c.cloud.Bodies("ports")) != 1 {
			t.Fatalf("restarts %d, ports %d", c.restarts(), len(c.cloud.Bodies("ports")))
		}
	})
	try("a server that missed its interface restarts once", func(t *testing.T, c *ovhCase) {
		p, _ := joined(c, "GRA")
		f := quick
		f.Console = []string{"running 'init' at\nUnable to find a system nic for fa:16"}
		c.with(f).must("servers.create", p, nil)
		if c.restarts() != 1 {
			t.Fatalf("restarts: %d", c.restarts())
		}
	})
	try("an interface lost in the answer is not joined twice", func(t *testing.T, c *ovhCase) {
		p, _ := joined(c, "GRA")
		f := quick
		// key, server, interface
		f.FailAtWrite, f.Hidden = 3, 100*time.Millisecond
		c.with(f).must("servers.create", p, nil)
		if n := len(c.cloud.Bodies("ports")); n != 1 {
			t.Fatalf("interfaces: %d", n)
		}
	})
	try("a restart lost in the answer is not asked twice", func(t *testing.T, c *ovhCase) {
		p, _ := joined(c, "GRA")
		f := quick
		f.Console = []string{"running 'init' at\nUnable to find a system nic for fa:16"}
		// key, server, interface, restart
		f.FailAtWrite = 4
		c.with(f).must("servers.create", p, nil)
		if c.restarts() != 1 {
			t.Fatalf("restarts: %d", c.restarts())
		}
	})
	try("no room", func(t *testing.T, c *ovhCase) {
		f := quick
		f.NoRoom = true
		o := c.with(f).run("servers.create", ovhServer, nil)
		if o.State != contract.Failed || o.Error.Code != protocol.Capacity || len(o.Resources) != 1 {
			t.Fatalf("%s %v %v", o.State, o.Error, o.Resources)
		}
		c.clean(t, c.p, o.Resources)
	})
	try("volumes are in the zone OVHcloud chose", func(t *testing.T, c *ovhCase) {
		p := ovhServer
		p.Location = "eu-west-par"
		var s contract.Server
		c.must("servers.create", p, &s)
		if s.Zone != "eu-west-par-b" || len(s.Volumes) != 2 || s.Volumes[0].Device == "" || s.Volumes[0].Role != "shared" || s.Volumes[0].SizeGb != 20 {
			t.Fatalf("%+v", s)
		}
	})
	try("a chosen zone", func(t *testing.T, c *ovhCase) {
		p := ovhServer
		p.Location, p.Zone = "eu-west-par", "eu-west-par-c"
		var s contract.Server
		if c.must("servers.create", p, &s); s.Zone != "eu-west-par-c" || s.Location != "EU-WEST-PAR" {
			t.Fatalf("%+v", s)
		}
	})
	try("what cannot be made is refused before anything is", func(t *testing.T, c *ovhCase) {
		n := c.network("SBG")
		c.with(quick)
		for field, change := range map[string]func(*contract.CreateServerParams){
			"location":  func(p *contract.CreateServerParams) { p.Location = "nowhere" },
			"machine":   func(p *contract.CreateServerParams) { p.Machine = "b9-1" },
			"image":     func(p *contract.CreateServerParams) { p.Image.Version = "9.04" },
			"networks":  func(p *contract.CreateServerParams) { p.Networks = []contract.ServerNetwork{{Ref: n.Ref}} },
			"diskGb":    func(p *contract.CreateServerParams) { p.DiskGb = 500 },
			"firewalls": func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{{ID: "x"}} },
			"bootstrap": func(p *contract.CreateServerParams) { p.Bootstrap = &contract.Bootstrap{Script: "#cloud-config"} },
			"name":      func(p *contract.CreateServerParams) { p.Name = "" },
		} {
			p := ovhServer
			change(&p)
			if o := c.run("servers.create", p, nil); o.State != contract.Failed || o.Error.Field != field {
				t.Errorf("%s: %s %v", field, o.State, o.Error)
			}
		}
		if c.cloud.Writes() != 0 {
			t.Fatal("something was made")
		}
	})
	try("networks have no gateway and hide their mark", func(t *testing.T, c *ovhCase) {
		n := c.network("GRA")
		if n.Name != "net" || len(n.Subnets) != 2 || n.Subnets[0].Gateway != "" || n.Labels[contract.LabelInstallation] != home {
			t.Fatalf("%+v", n)
		}
		var l contract.NetworksResult
		if err := c.ask("networks.list", contract.ListParams{}, &l); err != nil || len(l.Networks) != 1 {
			t.Fatalf("%v %+v", err, l)
		}
		// Flui saved ids with their region before modules.
		var again contract.Network
		if err := c.ask("networks.get", contract.RefParams{Ref: contract.Ref{ID: "GRA11/" + n.ID}}, &again); err != nil || again.ID != n.ID {
			t.Fatalf("%v %+v", err, again)
		}
	})
	try("a network in use stays whole", func(t *testing.T, c *ovhCase) {
		p, n := joined(c, "GRA")
		var s contract.Server
		c.must("servers.create", p, &s)
		r := NewRecord("networks.delete", home, "k", contract.RefParams{Ref: n.Ref})
		var err error
		if _, err = r.Advance(c.p, c.connection, time.Second*20); !protocol.Is(err, protocol.Conflict) {
			t.Fatalf("%v", err)
		}
		if len(c.cloud.Bodies("subnets")) != 2 {
			t.Fatal("a subnet was deleted")
		}
		c.must("networks.detachServer", contract.ServerNetworkParams{Ref: n.Ref, Server: s.Ref}, &s)
		c.must("networks.attachServer", contract.ServerNetworkParams{Ref: n.Ref, Server: s.Ref}, &s)
		if len(s.Addresses.Private) != 1 {
			t.Fatalf("%+v", s)
		}
		c.must("servers.delete", contract.RefParams{Ref: contract.Ref{ID: s.ID}}, nil)
		c.must("networks.delete", contract.RefParams{Ref: n.Ref}, nil)
		c.expect(t, 0)
	})
	try("volumes", func(t *testing.T, c *ovhCase) {
		var s contract.Server
		c.must("servers.create", ovhServer, &s)
		ref := s.Volumes[0].Ref
		var v contract.Volume
		if c.must("volumes.expand", contract.ExpandVolumeParams{Ref: ref, SizeGb: 30}, &v); v.SizeGb != 30 || v.Server != s.ID || v.CreatedAt == nil {
			t.Fatalf("%+v", v)
		}
		if o := c.run("volumes.delete", contract.RefParams{Ref: ref}, nil); o.State != contract.Failed || o.Error.Code != protocol.Conflict {
			t.Fatalf("a volume in use: %s %v", o.State, o.Error)
		}
		v = contract.Volume{}
		if c.must("volumes.detach", contract.RefParams{Ref: ref}, &v); v.Server != "" {
			t.Fatalf("%+v", v)
		}
		c.must("volumes.delete", contract.RefParams{Ref: ref}, nil)
		var l contract.VolumesResult
		if err := c.ask("volumes.list", contract.ListParams{Labels: contract.Labels{"managed-by": "flui-cloud"}}, &l); err != nil || len(l.Volumes) != 1 {
			t.Fatalf("%v %+v", err, l)
		}
	})
	try("power, console and rescue", func(t *testing.T, c *ovhCase) {
		p := ovhServer
		p.Volumes = nil
		var s contract.Server
		c.must("servers.create", p, &s)
		ref := contract.RefParams{Ref: contract.Ref{ID: s.ID}}
		if c.must("servers.power", contract.PowerParams{Ref: ref.Ref, To: "off"}, &s); s.Status != contract.ServerStopped {
			t.Fatalf("%+v", s)
		}
		if c.must("servers.power", contract.PowerParams{Ref: ref.Ref, To: "on"}, &s); s.Status != contract.ServerRunning {
			t.Fatalf("%+v", s)
		}
		c.must("servers.power", contract.PowerParams{Ref: ref.Ref, To: "reboot"}, nil)
		var r contract.RescueResult
		if c.must("rescue.enter", ref, &r); r.InitialUser != "debian" {
			t.Fatalf("%+v", r)
		}
		if err := c.ask("servers.get", ref, &s); err != nil || !s.Rescue {
			t.Fatalf("%v %+v", err, s)
		}
		c.must("rescue.leave", ref, nil)
		var out contract.ConsoleOutput
		var url contract.ConsoleURL
		if err := c.ask("console.output", contract.ConsoleParams{Ref: ref.Ref}, &out); err != nil || out.Text == "" {
			t.Fatal(err)
		}
		if err := c.ask("console.url", ref, &url); err != nil || url.URL == "" {
			t.Fatal(err)
		}
		if err := c.ask("servers.get", contract.RefParams{Ref: contract.Ref{ID: "nothing"}}, nil); !protocol.Is(err, protocol.NotFound) {
			t.Fatalf("%v", err)
		}
	})
	try("lists longer than a page", func(t *testing.T, c *ovhCase) {
		p := ovhServer
		p.Volumes = nil
		for i := range 5 {
			p.Name = fmt.Sprintf("node-%d", i)
			c.must("servers.create", p, nil)
		}
		var l contract.ServersResult
		if err := c.ask("servers.list", contract.ListParams{}, &l); err != nil || len(l.Servers) != 5 {
			t.Fatalf("%v %d", err, len(l.Servers))
		}
	})
	try("SSH keys", func(t *testing.T, c *ovhCase) {
		k := contract.EnsureSSHKeyParams{Name: "k", PublicKey: "ssh-ed25519 AAAA one",
			Labels: contract.Labels{contract.LabelManagedBy: "flui-cloud", contract.LabelInstallation: home}}
		var r contract.EnsureSSHKeyResult
		if err := c.ask("sshKeys.ensure", k, &r); err != nil || !r.Created || c.cloud.Writes() != len(fakeopenstack.Regions) {
			t.Fatalf("%v %+v %d", err, r, c.cloud.Writes())
		}
		k.PublicKey = "ssh-ed25519 AAAA another comment"
		if err := c.ask("sshKeys.ensure", k, &r); err != nil || r.Created {
			t.Fatalf("%v %+v", err, r)
		}
		k.PublicKey = "ssh-ed25519 BBBB"
		if err := c.ask("sshKeys.ensure", k, nil); !protocol.Is(err, protocol.Conflict) {
			t.Fatalf("%v", err)
		}
		var l contract.SSHKeysResult
		if err := c.ask("sshKeys.list", nil, &l); err != nil || len(l.Keys) != 1 {
			t.Fatalf("%v %+v", err, l)
		}
		if got := l.Keys[0].Labels; got[contract.LabelManagedBy] != "flui-cloud" || got[contract.LabelInstallation] != home {
			t.Fatalf("labels: %v", got)
		}
		for range 2 {
			if err := c.ask("sshKeys.delete", contract.RefParams{Ref: l.Keys[0].Ref}, nil); err != nil {
				t.Fatal(err)
			}
		}
	})
	try("a token that stopped working", func(t *testing.T, c *ovhCase) {
		if err := c.ask("servers.list", contract.ListParams{}, nil); err != nil {
			t.Fatal(err)
		}
		c.with(fakeopenstack.Faults{DropTokens: true})
		if err := c.ask("servers.list", contract.ListParams{}, nil); err != nil {
			t.Fatal(err)
		}
	})
	try("one storage key for the project", func(t *testing.T, c *ovhCase) {
		var a, b contract.IssuedKey
		c.must("objectStorage.issueKey", contract.IssueKeyParams{Bucket: "b", Location: "gra", Name: "n"}, &a)
		c.must("objectStorage.issueKey", contract.IssueKeyParams{Bucket: "c", Location: "gra", Name: "m"}, &b)
		if a.SecretKey == "" || a.AccessKey != b.AccessKey || c.cloud.Writes() != 1 {
			t.Fatalf("%+v %+v", a, b)
		}
	})
	try("what the account can do", func(t *testing.T, c *ovhCase) {
		var r contract.ConnectionReport
		if err := c.ask("connection.check", nil, &r); err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, l := range r.Locations {
			ids = append(ids, l.ID)
		}
		if !slices.Equal(ids, []string{"EU-WEST-PAR", "GRA", "SBG"}) || r.Account.Fingerprint != "ovh:"+fakeopenstack.Project || len(r.Limits) != 6 {
			t.Fatalf("%v %+v", ids, r)
		}
	})
	try("machines", func(t *testing.T, c *ovhCase) {
		list := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, priceList) }))
		t.Cleanup(list.Close)
		c.connection.Settings["priceListUrl"] = list.URL
		var m contract.MachinesResult
		if err := c.ask("catalogue.machines", contract.MachinesParams{}, &m); err != nil {
			t.Fatal(err)
		}
		if len(m.Machines) != 2 || m.Machines[0].ID != "d2-4" || m.Machines[0].MemoryGb != 4 || m.Machines[0].CPU != "shared" || len(m.Machines[0].Offers) != 3 ||
			m.Machines[0].Offers[0].Hourly.Net != "0.0206" || m.Machines[0].Offers[0].Available != nil || m.Machines[1].Offers[0].Hourly != nil {
			t.Fatalf("%+v", m.Machines)
		}
		c.connection = &protocol.Connection{Settings: map[string]string{"priceListUrl": list.URL}}
		if err := c.ask("catalogue.machines", contract.MachinesParams{Location: "SBG7"}, &m); err != nil || len(m.Machines) != 2 || len(m.Machines[0].Offers) != 1 || m.Machines[1].ID != "two-8" || m.Machines[1].Disk.Gb != 250 {
			t.Fatalf("without an account: %v %+v", err, m.Machines)
		}
		var p contract.PricesResult
		if err := c.ask("catalogue.prices", nil, &p); err != nil || p.VolumePerGbMonth.Net != "0.04307" || p.VATRate != "20" {
			t.Fatalf("%v %+v", err, p)
		}
	})
	try("a password is not sent in the clear", func(t *testing.T, c *ovhCase) {
		c.connection.Settings["authUrl"] = "http://example.com/v3"
		if err := c.ask("connection.check", nil, nil); !protocol.Is(err, protocol.InvalidRequest) {
			t.Fatalf("%v", err)
		}
	})
}

const priceList = `{"locale":{"currencyCode":"EUR","taxRate":20},"addons":[
{"planCode":"d2-4.consumption","pricings":[{"price":2060000}],"blobs":{"commercial":{"brickSubtype":"discovery"},"technical":{"cpu":{"cores":2},"memory":{"size":4},"storage":{"disks":[{"capacity":50}]}}}},
{"planCode":"d2-4.consumption.LZ.EU","pricings":[{"price":9060000}],"blobs":{"technical":{"cpu":{"cores":2},"memory":{"size":4}}}},
{"planCode":"a100-180.consumption","pricings":[{"price":300000000}],"blobs":{"technical":{"cpu":{"cores":15},"memory":{"size":180}}}},
{"planCode":"x9-8.consumption","pricings":[{"price":200000000}],"blobs":{"technical":{"cpu":{"cores":4},"memory":{"size":8},"gpu":{"model":"NVIDIA","number":1}}}},
{"planCode":"b300-1920.consumption","pricings":[{"price":8560000000}],"blobs":{"technical":{"cpu":{"cores":240},"memory":{"size":1920}}}},
{"planCode":"two-8.consumption","pricings":[{"price":100000000}],"blobs":{"technical":{"cpu":{"cores":4},"memory":{"size":8},"storage":{"disks":[{"capacity":50},{"capacity":100,"number":2}]}}}},
{"planCode":"bm-1.consumption","pricings":[{"price":100}],"blobs":{"technical":{"storage":{"disks":[{"capacity":0.5}]}}}},
{"planCode":"zz9-8.consumption","pricings":[{"price":0}],"blobs":{"technical":{"cpu":{"cores":4},"memory":{"size":8}}}},
{"planCode":"new-1.consumption","pricings":[{"price":100}],"blobs":{"technical":{"cpu":{"cores":"many"}}}},
{"planCode":"volume.classic.consumption","pricings":[{"price":5900}]}]}`

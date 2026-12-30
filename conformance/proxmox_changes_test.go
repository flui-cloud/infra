package conformance

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeproxmox"
	"github.com/flui-cloud/infra/protocol"
)

func TestProxmoxChanges(t *testing.T) {
	t.Parallel()
	try := onProxmox(t)
	one := func(c *proxmoxCase) (s contract.Server) {
		c.must("servers.create", proxmoxServer("one", "10.0.0.11"), &s)
		return s
	}
	try("on, off and again", func(t *testing.T, c *proxmoxCase) {
		s := one(c)
		for _, step := range []struct {
			to, asks string
			then     contract.ServerStatus
		}{{"off", "post qemu status shutdown", contract.ServerStopped}, {"on", "post qemu status start", contract.ServerRunning}, {"reboot", "post qemu status reboot", contract.ServerRunning}} {
			before := c.cloud.Asked(step.asks)
			for range 2 {
				var got contract.Server
				if c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: step.to}, &got); got.Status != step.then {
					t.Fatalf("%s: %+v", step.to, got)
				}
			}
			if n := c.cloud.Asked(step.asks) - before; n != 1 && step.to != "reboot" {
				t.Fatalf("%s was asked %d times", step.to, n)
			}
		}
		c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: "off"}, nil)
		c.refused(protocol.Conflict, "not running", "servers.power", contract.PowerParams{Ref: s.Ref, To: "reboot"})
		c.refused(protocol.InvalidRequest, "on, off or rebooted", "servers.power", contract.PowerParams{Ref: s.Ref, To: "sleep"})
	})
	try("a reboot whose answer is lost", func(t *testing.T, c *proxmoxCase) {
		s := one(c)
		time.Sleep(1200 * time.Millisecond)
		c.cloud.SetFaults(fakeproxmox.Faults{Ready: 1500 * time.Millisecond, FailAtWrite: 1})
		c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: "reboot"}, nil)
		if c.cloud.Asked("post qemu status reboot") != 1 {
			t.Fatalf("%v", c.cloud.Calls)
		}
	})
	try("a server that just came up is not asked to reboot yet", func(t *testing.T, c *proxmoxCase) {
		s := one(c)
		f := quickProxmox
		f.Boots = 900 * time.Millisecond
		c.cloud.SetFaults(f)
		for _, to := range []string{"reboot", "off", "on", "reboot"} {
			c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: to}, nil)
		}
		if c.cloud.Asked("post qemu status reboot") != 2 || c.cloud.Asked("post qemu status reset") != 0 {
			t.Fatalf("%v", c.cloud.Calls)
		}
	})
	try("a reboot that does not happen", func(t *testing.T, c *proxmoxCase) {
		s := one(c)
		f := quickProxmox
		f.Broken = map[string][]string{"qmreboot": {"VM quit/powerdown failed - got timeout"}}
		c.cloud.SetFaults(f)
		if c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: "reboot"}, nil); c.cloud.Asked("post qemu status reboot") != 1 || c.cloud.Asked("post qemu status reset") != 1 {
			t.Fatalf("%v", c.cloud.Calls)
		}
		time.Sleep(1200 * time.Millisecond)
		f.Broken = map[string][]string{"qmreboot": {"VM is locked (backup)"}}
		c.cloud.SetFaults(f)
		before := c.cloud.Asked("post qemu status reboot")
		if c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: "reboot"}, nil); c.cloud.Asked("post qemu status reboot") != before+2 {
			t.Fatalf("%v", c.cloud.Calls)
		}
	})
	try("a copy somebody made is theirs", func(t *testing.T, c *proxmoxCase) {
		s := one(c)
		c.cloud.Copy(101, 120)
		var l contract.ServersResult
		if c.told("servers.list", contract.ListParams{}, &l); len(l.Servers) != 1 || l.Servers[0].ID != s.ID {
			t.Fatalf("%+v", l)
		}
		var found contract.FindResult
		if c.told("resources.find", contract.FindParams{Installation: home}, &found); len(found.Resources) != 1 {
			t.Fatalf("%+v", found)
		}
		_, id, _ := strings.Cut(s.ID, ":")
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: []contract.Resource{{Ref: contract.Ref{ID: "120:" + id}, Type: contract.TypeServer}, found.Resources[0]}}, nil)
		if left := c.cloud.Things(); len(left) != 1 || left[0] != "server 120" {
			t.Fatalf("%v", left)
		}
	})
	try("a server on the move is not gone", func(t *testing.T, c *proxmoxCase) {
		s := one(c)
		f := quickProxmox
		f.Moving = 101
		c.cloud.SetFaults(f)
		var l contract.ServersResult
		if c.told("servers.list", contract.ListParams{}, &l); len(l.Servers) != 1 || l.Servers[0].Location != fakeproxmox.Other {
			t.Fatalf("%+v", l)
		}
		c.cloud.SetFaults(f)
		c.must("servers.delete", ref(s.Ref), nil)
		c.expect(t, 0)
	})
	try("a server that moved, and one with more notes", func(t *testing.T, c *proxmoxCase) {
		s := one(c)
		c.cloud.Move(101, fakeproxmox.Other)
		c.cloud.Edit(101, func(m fakeproxmox.M) {
			m["description"] = "Mine.\r\n" + m["description"].(string) + "\nAsk Anna first."
		})
		var got contract.Server
		if c.told("servers.get", ref(s.Ref), &got); got.Location != fakeproxmox.Other || got.ID != s.ID {
			t.Fatalf("%+v", got.Ref)
		}
		c.must("servers.delete", ref(s.Ref), nil)
		c.expect(t, 0)
	})
	try("another server under the same number", func(t *testing.T, c *proxmoxCase) {
		s := one(c)
		c.cloud.Again(101, fakeproxmox.M{"name": "theirs", "tags": "flui", "description": "Not Flui's"})
		var l contract.ServersResult
		if c.told("servers.list", contract.ListParams{}, &l); len(l.Servers) != 0 {
			t.Fatalf("%+v", l)
		}
		if err := c.ask("servers.get", ref(s.Ref), nil); !protocol.Is(err, protocol.NotFound) {
			t.Fatal(err)
		}
		c.must("servers.delete", ref(s.Ref), nil)
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: []contract.Resource{{Ref: s.Ref, Type: contract.TypeServer}}}, nil)
		c.expect(t, 1)
	})
	try("servers that cannot go now", func(t *testing.T, c *proxmoxCase) {
		s := one(c)
		c.cloud.Edit(101, func(m fakeproxmox.M) { m["protection"] = 1 })
		c.refused(protocol.Conflict, "protected in Proxmox", "servers.delete", ref(s.Ref))
		c.cloud.Edit(101, func(m fakeproxmox.M) { m["protection"] = 0 })
		c.cloud.Lock(101, "backup")
		go func() { time.Sleep(200 * time.Millisecond); c.cloud.Lock(101, "") }()
		c.must("servers.delete", ref(s.Ref), nil)
		c.expect(t, 0)
	})
	try("a computer that is off", func(t *testing.T, c *proxmoxCase) {
		s := one(c)
		f := quickProxmox
		f.Off = fakeproxmox.Node
		c.cloud.SetFaults(f)
		for method, params := range map[string]any{"servers.list": contract.ListParams{}, "servers.get": ref(s.Ref)} {
			if err := c.ask(method, params, nil); !protocol.Is(err, protocol.Unavailable) {
				t.Fatalf("%s: %v", method, err)
			}
		}
		if err := c.ask("servers.get", ref(contract.Ref{ID: "555:abc"}), nil); !protocol.Is(err, protocol.NotFound) {
			t.Fatal(err)
		}
	})
	try("volumes", func(t *testing.T, c *proxmoxCase) {
		s := one(c)
		var l contract.VolumesResult
		if c.told("volumes.list", contract.ListParams{Labels: contract.Labels{"flui-cluster-id": "c1", contract.LabelRole: "shared"}}, &l); len(l.Volumes) != 1 || l.Volumes[0].Name != "node-1-shared" || l.Volumes[0].Server != s.ID {
			t.Fatalf("%+v", l)
		}
		at := l.Volumes[0].Ref
		var v contract.Volume
		for range 2 {
			if c.must("volumes.expand", contract.ExpandVolumeParams{Ref: at, SizeGb: 30}, &v); v.SizeGb != 30 {
				t.Fatalf("%+v", v)
			}
		}
		if c.told("volumes.get", ref(at), &v); v.SizeGb != 30 || c.cloud.Asked("put qemu resize") != 2 || c.cloud.Body("put qemu resize")["disk"] != "scsi1" {
			t.Fatalf("%+v %v", v, c.cloud.Calls)
		}
		c.refused(protocol.InvalidRequest, "cannot be made smaller", "volumes.expand", contract.ExpandVolumeParams{Ref: at, SizeGb: 10})
		for _, id := range []string{"x", s.ID, s.ID + ":9", "555:abc:1"} {
			if err := c.ask("volumes.get", ref(contract.Ref{ID: id}), nil); !protocol.Is(err, protocol.NotFound) {
				t.Fatalf("%s: %v", id, err)
			}
		}
	})
}

func TestProxmoxConnection(t *testing.T) {
	t.Parallel()
	try := onProxmox(t)
	try("what is there", func(t *testing.T, c *proxmoxCase) {
		var r contract.ConnectionReport
		c.told("connection.check", struct{}{}, &r)
		if len(r.Locations) != 2 || !r.Locations[0].Available || len(r.Unavailable) != 0 || len(r.Warnings) != 0 || r.Account.FromCredential || !strings.HasPrefix(r.Account.Fingerprint, "proxmox:") {
			t.Fatalf("%+v", r)
		}
		for field, want := range map[string]string{"storage": "local-lvm", "images": "local", "bridge": "vmbr0"} {
			if got := r.Choices[field]; len(got) != 1 || got[0].Value != want {
				t.Fatalf("%s: %+v", field, got)
			}
		}
		var m contract.MachinesResult
		c.told("catalogue.machines", contract.MachinesParams{Location: fakeproxmox.Other}, &m)
		for _, one := range m.Machines {
			if o := one.Offers[0]; len(one.Offers) != 1 || !o.Orderable || *o.Available != (one.MemoryGb <= 12) {
				t.Fatalf("%+v", one)
			}
		}
		if len(m.Machines) != 7 {
			t.Fatalf("%d machines", len(m.Machines))
		}
	})
	try("what is missing", func(t *testing.T, c *proxmoxCase) {
		f := quickProxmox
		f.Lacking, f.NoImport, f.Off = []string{"VM.PowerMgmt", "Sys.AccessNetwork"}, true, fakeproxmox.Other
		c.cloud.SetFaults(f)
		var r contract.ConnectionReport
		c.told("connection.check", struct{}{}, &r)
		why := map[string]string{}
		for _, m := range r.Unavailable {
			why[m.Method] = m.Reason
		}
		if len(why) != 3 || !strings.Contains(why["servers.create"], "VM.PowerMgmt on /vms, Sys.AccessNetwork on /nodes") || why["servers.power"] == "" || why["servers.delete"] == "" {
			t.Fatalf("%v", why)
		}
		if len(r.Warnings) != 1 || r.Warnings[0].Code != "no_image_storage" || r.Locations[1].Available {
			t.Fatalf("%+v", r)
		}
		f.Lacking = []string{"Sys.Audit"}
		c.cloud.SetFaults(f)
		c.told("connection.check", struct{}{}, &r)
		if err := c.ask("catalogue.machines", contract.MachinesParams{}, nil); !protocol.Is(err, protocol.PermissionDenied) || len(r.Unavailable) != 2 {
			t.Fatalf("%v %+v", err, r.Unavailable)
		}
		f.Release = "8.3.5"
		c.cloud.SetFaults(f)
		if err := c.ask("connection.check", struct{}{}, nil); !protocol.Is(err, protocol.NotSupported) || !strings.Contains(err.Error(), "8.3.5") {
			t.Fatal(err)
		}
	})
	try("connections that cannot be", func(t *testing.T, c *proxmoxCase) {
		for _, one := range []struct {
			key, value, says string
			code             protocol.Code
		}{{"address", "pve.example.com:8006", "start with https://", protocol.InvalidRequest}, {"address", "http://pve.example.com:8006", "start with https://", protocol.InvalidRequest},
			{"address", "https://pve.example.com:8006/#v1", "only https://", protocol.InvalidRequest}, {"tokenId", "flui", "user@realm!name", protocol.InvalidRequest},
			{"token", "", "needs the secret", protocol.InvalidCredentials}, {"token", "wrong", "refused the API token", protocol.InvalidCredentials}, {"fingerprint", "AB:CD", "SHA-256", protocol.InvalidRequest}} {
			conn := withToken()
			conn.Settings["address"] = c.connection.Settings["address"]
			if one.key == "token" {
				conn.Secrets["token"] = one.value
			} else {
				conn.Settings[one.key] = one.value
			}
			if _, err := c.p.Call("connection.check", conn, struct{}{}, nil, 20*time.Second); !protocol.Is(err, one.code) || !strings.Contains(err.Error(), one.says) {
				t.Fatalf("%s %q: %v", one.key, one.value, err)
			}
		}
	})
	try("a certificate Proxmox made by itself", func(t *testing.T, c *proxmoxCase) {
		safe := httptest.NewTLSServer(c.cloud)
		t.Cleanup(func() { safe.CloseClientConnections(); safe.Close() })
		c.connection.Settings["address"] = safe.URL
		err := c.ask("connection.check", struct{}{}, nil)
		if !protocol.Is(err, protocol.InvalidRequest) || !strings.Contains(err.Error(), "not signed by a known authority") {
			t.Fatal(err)
		}
		_, after, _ := strings.Cut(err.Error(), "Its fingerprint is ")
		print, _, _ := strings.Cut(after, ". ")
		c.connection.Settings["fingerprint"] = print
		c.told("connection.check", struct{}{}, nil)
		c.connection.Settings["fingerprint"] = strings.Repeat("00:", 31) + "00"
		if err := c.ask("connection.check", struct{}{}, nil); !protocol.Is(err, protocol.InvalidRequest) || !strings.Contains(err.Error(), "another certificate") || !strings.Contains(err.Error(), print) {
			t.Fatal(err)
		}
	})
}

package conformance

import (
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeproxmox"
	"github.com/flui-cloud/infra/protocol"
)

// diskless is a server without volumes.
func diskless(name, ip string, change func(p *contract.CreateServerParams)) contract.CreateServerParams {
	p := proxmoxServer(name, ip)
	p.Volumes = nil
	if change != nil {
		change(&p)
	}
	return p
}

func TestProxmoxServers(t *testing.T) {
	t.Parallel()
	try := onProxmox(t)
	try("what Proxmox is asked for", func(t *testing.T, c *proxmoxCase) {
		var s, got contract.Server
		c.must("servers.create", proxmoxServer("Node 1", "10.0.0.11"), &s)
		made, disks := c.cloud.Body("post qemu"), c.cloud.Body("post qemu config")
		keys, _ := url.PathUnescape(made["sshkeys"].(string))
		if keys != "ssh-ed25519 AAAAC3Nza+/= flui@one\nssh-rsa AAAAB3 two" || made["name"] != "node-1" || made["memory"] != "4096" || made["ipconfig0"] != "ip=10.0.0.11/24,gw=10.0.0.1" || made["nameserver"] != "1.1.1.1 9.9.9.9" {
			t.Fatalf("%q %+v", keys, made)
		}
		if disks["scsi0"] != "local-lvm:0,import-from=local:import/flui-ubuntu-24.04-amd64.qcow2,discard=on" || disks["scsi1"] != "local-lvm:20,discard=on" || disks["boot"] != "order=scsi0" || c.cloud.Body("put qemu resize")["size"] != "40G" {
			t.Fatalf("%+v", disks)
		}
		c.told("servers.get", ref(s.Ref), &got)
		if got.Name != "Node 1" || got.Machine != "2c-4g" || got.Zone != fakeproxmox.Node || got.Status != contract.ServerRunning || got.InitialUser != "ubuntu" || got.CreatedAt == nil || got.Labels["flui-cluster-id"] != "c 1/é&=]" {
			t.Fatalf("%+v", got)
		}
		if got.Addresses.Private[0] != (contract.PrivateAddress{Network: "vmbr0", IP: "10.0.0.11"}) || got.Addresses.Public4 != "" {
			t.Fatalf("%+v", got.Addresses)
		}
		if v := got.Volumes[1]; v.Role != "data" || v.SizeGb != 10 || v.Device != "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-scsi2" {
			t.Fatalf("%+v", got.Volumes)
		}
	})
	try("an address of the internet, and a larger disk", func(t *testing.T, c *proxmoxCase) {
		var s contract.Server
		c.must("servers.create", diskless("one", "203.0.113.9", func(p *contract.CreateServerParams) { p.DiskGb = 80 }), &s)
		if s.Addresses.Public4 != "203.0.113.9" || !s.Addresses.Public4Survives || len(s.Addresses.Private) != 0 || c.cloud.Body("put qemu resize")["size"] != "80G" {
			t.Fatalf("%+v", s.Addresses)
		}
	})
	try("several at once share one image", func(t *testing.T, c *proxmoxCase) {
		var all sync.WaitGroup
		for i := range 4 {
			all.Go(func() {
				p := diskless(fmt.Sprintf("n%d", i), fmt.Sprintf("10.0.0.%d", 20+i), nil)
				if o := c.finish(t, c.p, NewRecord("servers.create", home, fmt.Sprintf("together-%d", i), p)); o.State != contract.Done {
					t.Errorf("%v", o.Error)
				}
			})
		}
		all.Wait()
		if len(c.cloud.Things()) != 4 || c.cloud.Asked("post storage download-url") != 1 {
			t.Fatalf("%v %v", c.cloud.Things(), c.cloud.Calls)
		}
	})
	try("servers that cannot be", func(t *testing.T, c *proxmoxCase) {
		c.must("servers.create", diskless("there", "10.0.0.5", nil), nil)
		for says, change := range map[string]func(p *contract.CreateServerParams){
			"first script":             func(p *contract.CreateServerParams) { p.Bootstrap = &contract.Bootstrap{Script: "#!/bin/sh"} },
			"no addresses to give":     func(p *contract.CreateServerParams) { p.PublicAddress = contract.FixedAddress },
			"no firewalls":             func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{{ID: "x"}} },
			"nobody could enter":       func(p *contract.CreateServerParams) { p.SSHKeys = nil },
			"on one line":              func(p *contract.CreateServerParams) { p.SSHKeys[0].PublicKey = "ssh-ed25519 A\nssh-rsa B" },
			"written like 2c-4g":       func(p *contract.CreateServerParams) { p.Machine = "large" },
			"pve1 has 16 processors":   func(p *contract.CreateServerParams) { p.Machine = "32c-4g" },
			"pve2 has 16 GB of memory": func(p *contract.CreateServerParams) { p.Machine, p.Location = "2c-32g", fakeproxmox.Other },
			"no computer named":        func(p *contract.CreateServerParams) { p.Location = "pve9" },
			"Ubuntu 24.04 or 22.04":    func(p *contract.CreateServerParams) { p.Image.Version = "20.04" },
			"which address":            func(p *contract.CreateServerParams) { p.Networks = nil },
			"not an IPv4 address":      func(p *contract.CreateServerParams) { p.Networks[0].Address.IP = "fd00::1" },
			"address of a gateway":     func(p *contract.CreateServerParams) { p.Networks[0].Address.Gateway = "10.0.0.1,ip6=auto" },
			"address of a DNS server":  func(p *contract.CreateServerParams) { p.Networks[0].Address.DNS = []string{"one"} },
			"at least 4 GB":            func(p *contract.CreateServerParams) { p.DiskGb = 2 },
			"at least 1 GB":            func(p *contract.CreateServerParams) { p.Volumes = []contract.VolumeToCreate{{Role: "x"}} },
			"too long for Proxmox":     func(p *contract.CreateServerParams) { p.Labels["x"] = strings.Repeat("a", 7000) },
		} {
			p := proxmoxServer("one", "10.0.0.11")
			change(&p)
			c.refused(protocol.InvalidRequest, says, "servers.create", p)
		}
		c.refused(protocol.Conflict, "already has the address", "servers.create", diskless("one", "10.0.0.5", nil))
		c.refused(protocol.Capacity, "12 GB of memory free", "servers.create", diskless("one", "10.0.0.6", func(p *contract.CreateServerParams) { p.Machine, p.Location = "4c-16g", fakeproxmox.Other }))
	})
	try("what a person has to choose", func(t *testing.T, c *proxmoxCase) {
		f := quickProxmox
		f.More = true
		c.cloud.SetFaults(f)
		// The usual names are not there: of the two with disks none is better.
		c.refused(protocol.InvalidRequest, "Choose one in the connection: ceph, fast", "servers.create", diskless("one", "10.0.0.11", nil))
		c.connection.Settings["storage"] = "slow"
		c.refused(protocol.InvalidRequest, `"slow" is no storage for the disks`, "servers.create", diskless("one", "10.0.0.11", nil))
		c.connection.Settings["storage"] = "fast"
		c.must("servers.create", diskless("one", "10.0.0.11", nil), nil)
		if at := c.cloud.Body("post qemu config")["scsi0"].(string); !strings.HasPrefix(at, "fast:0,import-from=ceph:import/") {
			t.Fatal(at)
		}
		f.NoImport = true
		c.cloud.SetFaults(fakeproxmox.Faults{NoImport: true})
		delete(c.connection.Settings, "storage")
		c.refused(protocol.InvalidRequest, "add Import to the content", "servers.create", diskless("two", "10.0.0.12", nil))
	})
	try("what goes wrong later is said", func(t *testing.T, c *proxmoxCase) {
		for i, one := range []struct{ sort, says string }{{"download", "unable to resolve host"}, {"qmcreate", "out of space"}, {"qmconfig", "no space left"}, {"resize", "volume group is full"}, {"qmstart", "start failed: KVM not available"}} {
			f := quickProxmox
			f.Broken = map[string][]string{one.sort: {one.says}}
			c.cloud.SetFaults(f)
			o := c.finish(t, c.p, NewRecord("servers.create", home, fmt.Sprintf("late-%d", i), diskless("one", fmt.Sprintf("10.0.0.%d", 30+i), nil)))
			if o.State != contract.Failed || !strings.Contains(o.Error.Message, one.says) {
				t.Fatalf("%s: %s %v", one.sort, o.State, o.Error)
			}
			// The first call for the image is remembered for a moment.
			time.Sleep(50 * time.Millisecond)
			c.clean(t, c.p, o.Resources)
		}
	})
	try("disks made by half", func(t *testing.T, c *proxmoxCase) {
		for half := range 5 {
			f := quickProxmox
			f.Half, f.Broken = half, map[string][]string{"qmconfig": {"cfs-lock 'storage-local-lvm' error: got lock request timeout"}}
			c.cloud.SetFaults(f)
			var s contract.Server
			if c.must("servers.create", proxmoxServer("one", fmt.Sprintf("10.0.0.%d", 40+half)), &s); len(s.Volumes) != 2 {
				t.Fatalf("%+v", s)
			}
			vmid, _, _ := strings.Cut(s.ID, ":")
			n := 0
			_, _ = fmt.Sscan(vmid, &n)
			c.cloud.Edit(n, func(m fakeproxmox.M) {
				for k := range m {
					if strings.HasPrefix(k, "unused") || m["ide2"] == nil {
						t.Errorf("after %d: %v", half, m)
					}
				}
			})
		}
	})
	try("an image somebody else brought in the meantime", func(t *testing.T, c *proxmoxCase) {
		f := quickProxmox
		f.Broken = map[string][]string{"download": {"refusing to override existing file 'flui-ubuntu-24.04-amd64.qcow2'"}}
		c.cloud.SetFaults(f)
		c.must("servers.create", diskless("one", "10.0.0.11", nil), nil)
	})
	try("a server that takes long to be made", func(t *testing.T, c *proxmoxCase) {
		c.must("servers.create", diskless("first", "10.0.0.10", nil), nil)
		// Longer than the module waits for something to show up.
		c.cloud.SetFaults(fakeproxmox.Faults{Ready: 700 * time.Millisecond, FailAtWrite: 1})
		c.must("servers.create", diskless("one", "10.0.0.11", nil), nil)
		if len(c.cloud.Things()) != 2 || c.cloud.Asked("post qemu") != 2 {
			t.Fatalf("%v", c.cloud.Things())
		}
	})
	try("a Proxmox that is busy", func(t *testing.T, c *proxmoxCase) {
		f := quickProxmox
		f.Refused = map[string][]fakeproxmox.Failure{"post qemu": {{Status: 500, Message: "unable to create VM 101 - VM 101 already exists on node 'pve2'"}, {Status: 500, Message: "unable to create VM 101 - unable to open file '/etc/pve/nodes/pve1/qemu-server/101.conf.tmp.1' - File exists"}},
			"post qemu config": {{Status: 500, Message: "can't lock file '/var/lock/qemu-server/lock-101.conf' - got timeout"}}}
		f.Broken = map[string][]string{"qmstart": {"can't lock file '/var/lock/qemu-server/lock-101.conf' - got timeout"}}
		c.cloud.SetFaults(f)
		c.must("servers.create", diskless("one", "10.0.0.11", nil), nil)
		if c.cloud.Asked("post qemu") != 1 || c.cloud.Asked("post qemu status start") != 2 {
			t.Fatalf("%v", c.cloud.Calls)
		}
	})
	try("a token that may do less", func(t *testing.T, c *proxmoxCase) {
		var s contract.Server
		c.must("servers.create", diskless("one", "10.0.0.11", nil), &s)
		f := quickProxmox
		f.Lacking = []string{"VM.Allocate"}
		c.cloud.SetFaults(f)
		c.refused(protocol.PermissionDenied, "needs VM.Allocate on /vms/101", "servers.create", diskless("two", "10.0.0.12", nil))
		// Proxmox shows nothing to who may not see it, which is not the same as
		// having nothing.
		f.Lacking = []string{"VM.Audit"}
		c.cloud.SetFaults(f)
		c.refused(protocol.PermissionDenied, "VM.Audit on /vms", "servers.delete", ref(s.Ref))
		for method, params := range map[string]any{"servers.list": contract.ListParams{}, "servers.get": ref(s.Ref), "volumes.list": contract.ListParams{}, "resources.find": contract.FindParams{Installation: home}} {
			if err := c.ask(method, params, nil); !protocol.Is(err, protocol.PermissionDenied) {
				t.Fatalf("%s: %v", method, err)
			}
		}
	})
}

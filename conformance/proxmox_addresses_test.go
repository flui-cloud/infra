package conformance

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeproxmox"
	"github.com/flui-cloud/infra/protocol"
)

func withAddresses(c *protocol.Connection, addresses string) *protocol.Connection {
	c.Settings["addresses"], c.Settings["gateway"] = addresses, "192.168.1.1"
	return c
}

// unaddressed is a server that leaves its address to the module.
func unaddressed(name string) contract.CreateServerParams {
	return diskless(name, "", func(p *contract.CreateServerParams) { p.Networks = nil })
}

func TestProxmoxChoosesAnAddress(t *testing.T) {
	t.Parallel()
	Run(t, Subject{
		Path: build(t, "flui-provider-proxmox", hastyProxmox), Hidden: 150 * time.Millisecond, Secrets: []string{fakeproxmox.Secret},
		New: func(t *testing.T) (World, *protocol.Connection) {
			c := fakeproxmox.New()
			return proxmoxWorld{c}, withAddresses(proxmoxAccount(t, c), "192.168.1.50-192.168.1.80/24")
		},
		Creations: []Creation{
			{Method: "servers.create", Things: 1, Params: unaddressed("Node 1"), Usable: func(value json.RawMessage) bool {
				var s contract.Server
				return json.Unmarshal(value, &s) == nil && len(s.Addresses.Private) == 1 && s.Addresses.Private[0].IP == "192.168.1.50"
			}},
		},
	})
}

// wrong is a connection the module refuses.
func (c *proxmoxCase) wrong(says string) {
	c.t.Helper()
	if err := c.ask("connection.check", struct{}{}, nil); err == nil || !strings.Contains(err.Error(), says) {
		c.t.Fatalf("%v, not %q", err, says)
	}
}

func TestProxmoxAddresses(t *testing.T) {
	t.Parallel()
	try := onProxmox(t)
	try("the first free one, and the usual DNS", func(t *testing.T, c *proxmoxCase) {
		withAddresses(c.connection, "192.168.1.50 - 192.168.1.51/24")
		var one, two, again contract.Server
		c.must("servers.create", unaddressed("one"), &one)
		if made := c.cloud.Body("post qemu"); made["ipconfig0"] != "ip=192.168.1.50/24,gw=192.168.1.1" || made["nameserver"] != "9.9.9.10 1.1.1.1" {
			t.Fatalf("%+v", made)
		}
		c.must("servers.create", unaddressed("two"), &two)
		if two.Addresses.Private[0].IP != "192.168.1.51" {
			t.Fatalf("%+v", two.Addresses)
		}
		c.refused(protocol.Capacity, "is taken by a server", "servers.create", unaddressed("three"))
		c.must("servers.delete", ref(one.Ref), nil)
		c.must("servers.create", unaddressed("four"), &again)
		if again.Addresses.Private[0].IP != "192.168.1.50" {
			t.Fatalf("%+v", again.Addresses)
		}
	})
	try("made together, each has its own", func(t *testing.T, c *proxmoxCase) {
		withAddresses(c.connection, "192.168.1.50-192.168.1.80/24")
		var all sync.WaitGroup
		var guard sync.Mutex
		seen := map[string]bool{}
		for i := range 5 {
			all.Go(func() {
				o := c.finish(t, c.p, NewRecord("servers.create", home, fmt.Sprintf("together-%d", i), unaddressed(fmt.Sprintf("n%d", i))))
				var s contract.Server
				if o.State != contract.Done || json.Unmarshal(o.Value, &s) != nil {
					t.Errorf("%v", o.Error)
					return
				}
				guard.Lock()
				defer guard.Unlock()
				seen[s.Addresses.Private[0].IP] = true
			})
		}
		all.Wait()
		if len(seen) != 5 {
			t.Fatalf("%v", seen)
		}
	})
	try("a server that is on keeps its address, whatever its number", func(t *testing.T, c *proxmoxCase) {
		withAddresses(c.connection, "192.168.1.50-192.168.1.80/24")
		var one, two, late contract.Server
		c.must("servers.create", unaddressed("one"), &one)
		c.must("servers.create", unaddressed("two"), &two)
		c.must("servers.delete", ref(one.Ref), nil)
		c.cloud.SetFaults(quickProxmox)
		r := NewRecord("servers.create", home, "late", unaddressed("late"))
		for c.cloud.Body("post qemu")["name"] != "late" || c.cloud.Asked("post qemu config") < 3 {
			if _, err := r.Advance(c.p, c.connection, 20*time.Second); err != nil {
				t.Fatal(err)
			}
		}
		number, _ := strconv.Atoi(strings.Split(one.ID, ":")[0])
		c.cloud.Edit(number, func(config fakeproxmox.M) {
			config["ipconfig0"] = "ip=" + two.Addresses.Private[0].IP + "/24,gw=192.168.1.1"
		})
		o := c.finish(t, c.p, r)
		if o.State != contract.Done || json.Unmarshal(o.Value, &late) != nil {
			t.Fatalf("%v", o.Error)
		}
		if late.Addresses.Private[0].IP != "192.168.1.50" || !strings.HasPrefix(late.ID, strings.Split(one.ID, ":")[0]+":") {
			t.Fatalf("%+v", late)
		}
	})
	try("without free addresses", func(t *testing.T, c *proxmoxCase) {
		c.refused(protocol.InvalidRequest, "which addresses are free", "servers.create", unaddressed("one"))
	})
	try("ranges that cannot be", func(t *testing.T, c *proxmoxCase) {
		for addresses, says := range map[string]string{
			"192.168.1.50": "first and the last", "192.168.1.50-192.168.1.80": "first and the last", "192.168.1.80-192.168.1.50/24": "first and the last",
			"192.168.1.50-192.168.2.80/24": "first and the last", "fd00::1-fd00::9/64": "first and the last", "192.168.1.1-192.168.1.80/24": "is one of the free addresses",
			"10.0.0.5-10.0.0.9/24": "address of the router", "192.168.1.0-192.168.1.9/24": "Leave them out", "192.168.1.9-192.168.1.255/24": "Leave them out",
		} {
			withAddresses(c.connection, addresses)
			c.wrong(says)
		}
		withAddresses(c.connection, "192.168.1.50-192.168.1.80/24").Settings["dns"] = "router"
		c.wrong("DNS server")
	})
}

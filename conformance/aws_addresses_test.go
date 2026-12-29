package conformance

import (
	"fmt"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

func TestAWSAddresses(t *testing.T) {
	t.Parallel()
	try := onAWS(t)
	try("a fixed address outlives a stop and leaves with its server", func(t *testing.T, c *awsCase) {
		for _, fixed := range []bool{true, false} {
			p := plain
			p.Name = fmt.Sprintf("node-%v", fixed)
			if fixed {
				p.PublicAddress = contract.FixedAddress
			}
			var before, off, after contract.Server
			c.must("servers.create", p, &before)
			c.must("servers.power", contract.PowerParams{Ref: before.Ref, To: "off"}, &off)
			c.must("servers.power", contract.PowerParams{Ref: before.Ref, To: "on"}, &after)
			if off.Status != contract.ServerStopped || after.Status != contract.ServerRunning || before.Addresses.Public4Survives != fixed ||
				(after.Addresses.Public4 == before.Addresses.Public4) != fixed {
				t.Fatalf("%v: %+v %+v %+v", fixed, before.Addresses, off, after.Addresses)
			}
			c.must("servers.power", contract.PowerParams{Ref: before.Ref, To: "reboot"}, nil)
			for range 2 {
				c.must("servers.delete", contract.RefParams{Ref: before.Ref}, nil)
			}
			c.expect(t, 0)
		}
	})
	try("a fixed address leaves although the deletion was cut short", func(t *testing.T, c *awsCase) {
		p := plain
		p.PublicAddress = contract.FixedAddress
		var s contract.Server
		c.must("servers.create", p, &s)
		f := quickAWS
		f.HangAtWrite = 1
		c.cloud.SetFaults(f)
		c.until(t, c.p, NewRecord("servers.delete", home, "del", contract.RefParams{Ref: s.Ref}), 1)
		c.p = c.start(t)
		c.must("servers.delete", contract.RefParams{Ref: contract.Ref{ID: s.ID}}, nil)
		c.expect(t, 0)
	})
	try("a server without a public address", func(t *testing.T, c *awsCase) {
		p := plain
		p.PublicAddress = contract.NoAddress
		var s contract.Server
		c.must("servers.create", p, &s)
		if s.Addresses.Public4 != "" || len(s.Addresses.Private) != 1 || len(s.Labels) != 4 {
			t.Fatalf("%+v %v", s.Addresses, s.Labels)
		}
		c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: "off"}, nil)
		c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: "on"}, &s)
		if s.Status != contract.ServerRunning || s.Addresses.Public4 != "" {
			t.Fatalf("%+v", s)
		}
		p.Name, p.PublicAddress = "node-2", "always"
		c.refused(protocol.InvalidRequest, "public address", "servers.create", p)
	})
	try("a fixed address moves, and goes with the server that has it", func(t *testing.T, c *awsCase) {
		first, second := plain, plain
		first.PublicAddress = contract.FixedAddress
		second.Name, second.PublicAddress = "node-2", contract.NoAddress
		var a, b contract.Server
		c.must("servers.create", first, &a)
		c.must("servers.create", second, &b)
		var l contract.AddressesResult
		c.told("addresses.list", contract.ListParams{Labels: contract.Labels{contract.LabelInstallation: home}}, &l)
		if len(l.Addresses) != 1 || l.Addresses[0].Server != a.ID || l.Addresses[0].IP != a.Addresses.Public4 {
			t.Fatalf("%+v", l)
		}
		move := contract.MoveAddressParams{Ref: l.Addresses[0].Ref, Server: b.Ref}
		other := NewRecord("addresses.move", neighbor, "theirs", move)
		if o := c.finish(t, c.p, other); o.State != contract.Failed {
			t.Fatal("another installation moved the address")
		}
		var at contract.FixedPublicAddress
		for range 2 {
			c.must("addresses.move", move, &at)
		}
		var now contract.Server
		c.told("servers.get", contract.RefParams{Ref: b.Ref}, &now)
		if at.Server != b.ID || now.Addresses.Public4 != a.Addresses.Public4 || !now.Addresses.Public4Survives {
			t.Fatalf("%+v %+v", at, now.Addresses)
		}
		c.must("servers.delete", contract.RefParams{Ref: a.Ref}, nil)
		c.expect(t, 2)
		c.must("servers.delete", contract.RefParams{Ref: b.Ref}, nil)
		c.expect(t, 0)
		move.Server = contract.Ref{ID: "i-0123"}
		c.refused(protocol.NotFound, "fixed address", "addresses.move", move)
	})
	try("the address of a server that is gone moves too", func(t *testing.T, c *awsCase) {
		first, second := plain, plain
		first.PublicAddress = contract.FixedAddress
		second.Name = "node-2"
		var a, b contract.Server
		c.must("servers.create", first, &a)
		c.must("servers.create", second, &b)
		c.cloud.End(a.ID)
		var l contract.AddressesResult
		c.told("addresses.list", contract.ListParams{}, &l)
		c.must("addresses.move", contract.MoveAddressParams{Ref: l.Addresses[0].Ref, Server: b.Ref}, nil)
		c.must("servers.delete", contract.RefParams{Ref: a.Ref}, nil)
		c.expect(t, 2)
	})
	try("an address on another server stays", func(t *testing.T, c *awsCase) {
		first, second := plain, plain
		first.PublicAddress = contract.FixedAddress
		second.Name = "node-2"
		var a, b, now contract.Server
		c.must("servers.create", first, &a)
		c.must("servers.create", second, &b)
		var l contract.AddressesResult
		c.told("addresses.list", contract.ListParams{}, &l)
		f := quickAWS
		f.HangAtWrite = 1
		c.cloud.SetFaults(f)
		c.until(t, c.p, NewRecord("addresses.move", home, "half", contract.MoveAddressParams{Ref: l.Addresses[0].Ref, Server: b.Ref}), 1)
		c.p = c.start(t)
		c.must("servers.delete", ref(b.Ref), nil)
		if c.told("servers.get", ref(a.Ref), &now); now.Addresses.Public4 != a.Addresses.Public4 {
			t.Fatalf("the address of a server that is still there was deleted: %+v", now.Addresses)
		}
	})
	try("a fixed address stays in its region", func(t *testing.T, c *awsCase) {
		here, there := plain, plain
		here.PublicAddress = contract.FixedAddress
		there.Name, there.Location, there.Zone = "node-2", "us-east-1", "us-east-1a"
		there.Networks = []contract.ServerNetwork{{Ref: contract.Ref{ID: c.cloud.Default("us-east-1"), Location: "us-east-1"}}}
		var a, b contract.Server
		c.must("servers.create", here, &a)
		c.must("servers.create", there, &b)
		var l contract.AddressesResult
		c.told("addresses.list", contract.ListParams{}, &l)
		c.refused(protocol.InvalidRequest, "An address stays in its region.", "addresses.move", contract.MoveAddressParams{Ref: l.Addresses[0].Ref, Server: b.Ref})
	})
}

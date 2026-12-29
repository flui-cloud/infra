package conformance

import (
	"strings"
	"testing"

	"github.com/flui-cloud/infra/contract"
)

func standingServer(c *googleCase) contract.Ref {
	var s contract.Server
	c.must("servers.create", simple("standing", nil), &s)
	return s.Ref
}

func TestGoogleAddresses(t *testing.T) {
	t.Parallel()
	try := onGoogle(t)
	pair := func(c *googleCase, second contract.PublicAddress) (a, b contract.Server, move contract.MoveAddressParams) {
		c.must("servers.create", simple("one", func(p *contract.CreateServerParams) { p.PublicAddress = contract.FixedAddress }), &a)
		c.must("servers.create", simple("two", func(p *contract.CreateServerParams) { p.PublicAddress = second }), &b)
		var l contract.AddressesResult
		c.told("addresses.list", contract.ListParams{Labels: contract.Labels{contract.LabelInstallation: home}}, &l)
		if len(l.Addresses) != 1 || l.Addresses[0].Server != a.ID || l.Addresses[0].IP != a.Addresses.Public4 {
			c.t.Fatalf("%+v", l)
		}
		return a, b, contract.MoveAddressParams{Ref: l.Addresses[0].Ref, Server: b.Ref}
	}
	for _, second := range []contract.PublicAddress{contract.NoAddress, ""} {
		try("a fixed address moves to a server with address "+string(second), func(t *testing.T, c *googleCase) {
			a, b, move := pair(c, second)
			if (b.Addresses.Public4 == "") != (second == contract.NoAddress) {
				t.Fatalf("%+v", b)
			}
			if o := c.finish(t, c.p, NewRecord("addresses.move", neighbor, "theirs", move)); o.State != contract.Failed {
				t.Fatal("another installation moved the address")
			}
			var at contract.FixedPublicAddress
			for range 2 {
				c.must("addresses.move", move, &at)
			}
			var lost, got contract.Server
			c.told("servers.get", ref(a.Ref), &lost)
			c.told("servers.get", ref(b.Ref), &got)
			if at.Server != b.ID || got.Addresses.Public4 != a.Addresses.Public4 || !got.Addresses.Public4Survives || lost.Addresses.Public4 == "" || lost.Addresses.Public4 == got.Addresses.Public4 {
				t.Fatalf("%+v %+v %+v", at, got.Addresses, lost.Addresses)
			}
			c.must("servers.delete", ref(a.Ref), nil)
			c.expect(t, 2)
			c.must("servers.delete", ref(b.Ref), nil)
			c.expect(t, 0)
		})
	}
	try("an address on another server stays", func(t *testing.T, c *googleCase) {
		a, b, move := pair(c, "")
		f := quickGoogle
		f.HangAtWrite = 1
		c.cloud.SetFaults(f)
		c.until(t, c.p, NewRecord("addresses.move", home, "half", move), 1)
		c.p = c.start(t)
		c.must("servers.delete", ref(b.Ref), nil)
		var s contract.Server
		if c.told("servers.get", ref(a.Ref), &s); s.Addresses.Public4 != a.Addresses.Public4 {
			t.Fatalf("the address of a server that is still there was deleted: %+v", s.Addresses)
		}
	})
	try("a move cut short ends as asked", func(t *testing.T, c *googleCase) {
		a, b, move := pair(c, "")
		for n := 1; n <= 5; n++ {
			f := quickGoogle
			f.HangAtWrite = n
			c.cloud.SetFaults(f)
			r := NewRecord("addresses.move", home, "cut"+strings.Repeat("i", n), move)
			c.until(t, c.p, r, n)
			c.p = c.start(t)
			var got, lost contract.Server
			if o := c.finish(t, c.p, r); o.State != contract.Done {
				t.Fatalf("%v", o.Error)
			}
			c.told("servers.get", ref(move.Server), &got)
			if move.Server.ID == b.ID {
				c.told("servers.get", ref(a.Ref), &lost)
				move.Server = a.Ref
			} else {
				c.told("servers.get", ref(b.Ref), &lost)
				move.Server = b.Ref
			}
			if got.Addresses.Public4 != a.Addresses.Public4 || lost.Addresses.Public4 == "" {
				t.Fatalf("change %d: %+v %+v", n, got.Addresses, lost.Addresses)
			}
		}
	})
	try("a fixed address leaves although the deletion was cut short", func(t *testing.T, c *googleCase) {
		var s contract.Server
		c.must("servers.create", simple("one", func(p *contract.CreateServerParams) { p.PublicAddress = contract.FixedAddress }), &s)
		f := quickGoogle
		f.HangAtWrite = 1
		c.cloud.SetFaults(f)
		c.until(t, c.p, NewRecord("servers.delete", home, "del", ref(s.Ref)), 1)
		c.p = c.start(t)
		c.must("servers.delete", ref(contract.Ref{ID: s.ID}), nil)
		c.expect(t, 0)
	})
}

package conformance

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeazure"
	"github.com/flui-cloud/infra/protocol"
)

func TestAzureAddresses(t *testing.T) {
	t.Parallel()
	try := onAzure(t)
	fixed := func(p *contract.CreateServerParams) { p.PublicAddress = contract.FixedAddress }
	pair := func(c *azureCase, second contract.PublicAddress) (a, b contract.Server, move contract.MoveAddressParams) {
		c.must("servers.create", unadorned("one", fixed), &a)
		c.must("servers.create", unadorned("two", func(p *contract.CreateServerParams) { p.PublicAddress = second }), &b)
		var l contract.AddressesResult
		c.told("addresses.list", contract.ListParams{Labels: contract.Labels{contract.LabelInstallation: home}}, &l)
		at := slices.IndexFunc(l.Addresses, func(x contract.FixedPublicAddress) bool { return x.Server == a.ID })
		if at < 0 || l.Addresses[at].IP != a.Addresses.Public4 {
			c.t.Fatalf("%+v", l)
		}
		return a, b, contract.MoveAddressParams{Ref: l.Addresses[at].Ref, Server: b.Ref}
	}
	for _, second := range []contract.PublicAddress{contract.NoAddress, "", contract.FixedAddress} {
		try("a fixed address moves to a server with address "+string(second), func(t *testing.T, c *azureCase) {
			a, b, move := pair(c, second)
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
			if at.Server != b.ID || got.Addresses.Public4 != a.Addresses.Public4 || lost.Addresses.Public4 == "" || lost.Addresses.Public4 == got.Addresses.Public4 {
				t.Fatalf("%+v %+v %+v", at, got.Addresses, lost.Addresses)
			}
			if got.Addresses.Private[0] != b.Addresses.Private[0] {
				t.Fatal("the private address changed")
			}
			c.must("servers.delete", ref(a.Ref), nil)
			if c.told("servers.get", ref(b.Ref), &got); got.Addresses.Public4 != a.Addresses.Public4 {
				t.Fatalf("the address went with the server that had lost it: %v", c.cloud.Things())
			}
			c.must("servers.delete", ref(b.Ref), nil)
			c.expect(t, 0)
		})
	}
	try("a move cut short ends as asked", func(t *testing.T, c *azureCase) {
		a, b, move := pair(c, "")
		other := map[string]contract.Ref{a.ID: b.Ref, b.ID: a.Ref}
		for n := 1; n <= 5; n++ {
			f := quickAzure
			f.HangAtWrite = n
			c.cloud.SetFaults(f)
			r := NewRecord("addresses.move", home, "cut"+strings.Repeat("i", n), move)
			c.until(t, c.p, r, n)
			c.p = c.start(t)
			if o := c.finish(t, c.p, r); o.State != contract.Done {
				t.Fatalf("%v", o.Error)
			}
			var got, lost contract.Server
			c.told("servers.get", ref(move.Server), &got)
			move.Server = other[move.Server.ID]
			c.told("servers.get", ref(move.Server), &lost)
			if got.Addresses.Public4 != a.Addresses.Public4 || lost.Addresses.Public4 == "" || len(c.cloud.Things()) != 6 {
				t.Fatalf("change %d: %+v %+v %v", n, got.Addresses, lost.Addresses, c.cloud.Things())
			}
		}
	})
	try("a server with the old name comes back", func(t *testing.T, c *azureCase) {
		a, _, move := pair(c, "")
		c.must("addresses.move", move, nil)
		c.must("servers.delete", ref(a.Ref), nil)
		var again contract.Server
		if c.must("servers.create", unadorned("one", fixed), &again); again.Addresses.Public4 == a.Addresses.Public4 {
			t.Fatalf("%+v", again)
		}
	})
	try("a change Azure gave up on is asked again", func(t *testing.T, c *azureCase) {
		a, b, move := pair(c, "")
		f := quickAzure
		f.Broken = map[string]int{"microsoft.network/networkinterfaces": 2}
		c.cloud.SetFaults(f)
		before := c.cloud.Asked("put networkInterfaces")
		c.must("addresses.move", move, nil)
		var got contract.Server
		if c.told("servers.get", ref(b.Ref), &got); got.Addresses.Public4 != a.Addresses.Public4 || c.cloud.Asked("put networkInterfaces") != before+3 {
			t.Fatalf("%+v %v", got.Addresses, c.cloud.Calls)
		}
	})
	try("an address on another server stays", func(t *testing.T, c *azureCase) {
		a, b, move := pair(c, "")
		name, _, _ := strings.Cut(move.Ref.ID, ":")
		c.cloud.Edit("Microsoft.Network/publicIPAddresses", name, func(f fakeazure.M) { f["tags"].(fakeazure.M)["flui-server"] = b.ID })
		c.must("servers.delete", ref(b.Ref), nil)
		var s contract.Server
		if c.told("servers.get", ref(a.Ref), &s); s.Addresses.Public4 != a.Addresses.Public4 {
			t.Fatalf("the address of a server that is still there was deleted: %+v", s.Addresses)
		}
	})
	try("an address stays in its region, and an ordinary one on its server", func(t *testing.T, c *azureCase) {
		_, b, move := pair(c, "")
		var n contract.Network
		c.must("networks.create", contract.CreateNetworkParams{Name: "far", Range: "10.1.0.0/16", Location: "westeurope"}, &n)
		var far contract.Server
		c.must("servers.create", unadorned("far", func(p *contract.CreateServerParams) { p.Location, p.Networks = "westeurope", in(n) }), &far)
		move.Server = far.Ref
		c.refused(protocol.InvalidRequest, "stays in its region", "addresses.move", move)
		var found contract.FindResult
		c.told("resources.find", contract.FindParams{Installation: home}, &found)
		for _, r := range found.Resources {
			if r.Role == "address" && strings.HasPrefix(r.ID, "two-") {
				move = contract.MoveAddressParams{Ref: r.Ref, Server: b.Ref}
			}
		}
		c.refused(protocol.InvalidRequest, "ordinary address", "addresses.move", move)
	})
	try("a fixed address leaves although the deletion was cut short", func(t *testing.T, c *azureCase) {
		var s contract.Server
		c.must("servers.create", unadorned("one", fixed), &s)
		f := quickAzure
		f.HangAtWrite = 1
		c.cloud.SetFaults(f)
		c.until(t, c.p, NewRecord("servers.delete", home, "del", ref(s.Ref)), 1)
		c.p = c.start(t)
		c.must("servers.delete", ref(contract.Ref{ID: s.ID}), nil)
		c.expect(t, 0)
	})
}

func TestAzureReading(t *testing.T) {
	t.Parallel()
	try := onAzure(t)
	try("the account", func(t *testing.T, c *azureCase) {
		var r contract.ConnectionReport
		c.told("connection.check", struct{}{}, &r)
		if !strings.HasPrefix(r.Account.Fingerprint, "azure:") || strings.Contains(r.Account.Fingerprint, "3333") || r.Account.Label != "flui-test" || r.Account.Kind != contract.AccountStandard ||
			len(r.Locations) != 3 || r.Locations[0].Name != "Milan" || r.Locations[0].Zone != "" || len(r.Warnings) != 0 {
			t.Fatalf("%+v", r)
		}
		f := quickAzure
		f.Trial = true
		c.cloud.SetFaults(f)
		if c.told("connection.check", struct{}{}, &r); r.Account.Kind != contract.AccountTrial {
			t.Fatalf("%+v", r)
		}
		f.Off = true
		c.cloud.SetFaults(f)
		if err := c.ask("connection.check", struct{}{}, nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "turned off") {
			t.Fatalf("%v", err)
		}
	})
	try("machines and prices", func(t *testing.T, c *azureCase) {
		var l contract.MachinesResult
		c.told("catalogue.machines", contract.MachinesParams{}, &l)
		one := func(id string) contract.Machine {
			for _, m := range l.Machines {
				if m.ID == id {
					return m
				}
			}
			t.Fatalf("no %s in %+v", id, l)
			return contract.Machine{}
		}
		small, arm, five, kept := one("Standard_B2s"), one("Standard_B2pls_v2"), one("Standard_D2as_v5"), one("Standard_E2as_v5")
		if small.Offers[0].Hourly.Net != "0.043754" || small.Offers[0].Hourly.Currency != "EUR" || small.CPU != "shared" || len(small.Offers) != 3 || len(small.Offers[0].Zones) != 3 ||
			arm.Architecture != contract.ARM || arm.Offers[0].Hourly.Net != "0.031" || five.CPU != "dedicated" || kept.Offers[0].Orderable || kept.Offers[0].Reason == "" || len(l.Machines) != 4 {
			t.Fatalf("%+v", l)
		}
		if five.Offers[0].Hourly != nil {
			t.Fatal("a price the list gives in two ways")
		}
		c.told("catalogue.machines", contract.MachinesParams{Location: "italynorth-3"}, &l)
		if slices.ContainsFunc(l.Machines, func(m contract.Machine) bool { return m.ID == "Standard_D2as_v5" }) || len(l.Machines) == 0 || len(l.Machines[0].Offers) != 1 {
			t.Fatalf("%+v", l)
		}
		var p contract.PricesResult
		c.told("catalogue.prices", contract.PricesParams{Location: "italynorth-1"}, &p)
		if p.VolumePerGbMonth.Net != "0.068365164" || p.OutboundTrafficPer.Net != "0.079304" || p.AddressPerHour.Net != "0.004558" {
			t.Fatalf("%+v %+v %+v", p.VolumePerGbMonth, p.OutboundTrafficPer, p.AddressPerHour)
		}
	})
	try("machines this subscription may not have", func(t *testing.T, c *azureCase) {
		f := quickAzure
		f.May = map[string]int{"Standard_B2s": 0, "Standard_B2pls_v2": 10}
		c.cloud.SetFaults(f)
		var l contract.MachinesResult
		c.told("catalogue.machines", contract.MachinesParams{Location: "italynorth"}, &l)
		for _, m := range l.Machines {
			if m.ID == "Standard_B2s" && (m.Offers[0].Orderable || !strings.Contains(m.Offers[0].Reason, "Quotas")) || m.ID == "Standard_B2pls_v2" && !m.Offers[0].Orderable {
				t.Fatalf("%+v", m)
			}
		}
	})
	try("a price list that asks to wait", func(t *testing.T, c *azureCase) {
		f := quickAzure
		f.PricesBusy = 2
		c.cloud.SetFaults(f)
		var l contract.MachinesResult
		c.told("catalogue.machines", contract.MachinesParams{Location: "italynorth"}, &l)
		if len(l.Machines) == 0 || l.Machines[0].Offers[0].Hourly == nil {
			t.Fatalf("%+v", l)
		}
	})
	try("without prices", func(t *testing.T, c *azureCase) {
		f := quickAzure
		f.NoPrices = true
		c.cloud.SetFaults(f)
		var r contract.ConnectionReport
		var l contract.MachinesResult
		c.told("connection.check", struct{}{}, &r)
		c.told("catalogue.machines", contract.MachinesParams{}, &l)
		if len(r.Warnings) != 1 || r.Warnings[0].Code != "no_prices" || len(l.Machines) == 0 || l.Machines[0].Offers[0].Hourly != nil {
			t.Fatalf("%+v", r)
		}
	})
	try("an application that may do nothing", func(t *testing.T, c *azureCase) {
		var s contract.Server
		c.must("servers.create", unadorned("one", nil), &s)
		f := quickAzure
		f.Forbidden = []string{"get"}
		c.cloud.SetFaults(f)
		for method, params := range map[string]any{"connection.check": struct{}{}, "servers.list": contract.ListParams{}, "servers.get": ref(s.Ref), "resources.find": contract.FindParams{Installation: home}} {
			if err := c.ask(method, params, nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "role Contributor") {
				t.Fatalf("%s: %v", method, err)
			}
		}
		f.Forbidden = []string{"get skus"}
		c.cloud.SetFaults(f)
		c.p = c.start(t)
		if err := c.ask("connection.check", struct{}{}, nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "Reader there") {
			t.Fatalf("a role in the resource group only: %v", err)
		}
		f.Forbidden = []string{"delete virtualMachines"}
		c.cloud.SetFaults(f)
		c.refused(protocol.PermissionDenied, "role Contributor", "servers.delete", ref(s.Ref))
	})
	try("connections that cannot be", func(t *testing.T, c *azureCase) {
		const other = "44444444-aaaa-4bbb-8ccc-000000000004"
		for _, one := range []struct {
			key, value, says string
			code             protocol.Code
		}{{"tenant", "", "Directory (tenant) ID", protocol.InvalidRequest}, {"client", "my app", "Application (client) ID", protocol.InvalidRequest}, {"resourceGroup", "a/b", "cannot be the name", protocol.InvalidRequest},
			{"clientSecret", "", "needs the client secret", protocol.InvalidCredentials}, {"clientSecret", other, "is the ID of the client secret", protocol.InvalidCredentials},
			{"clientSecret", "wrong", "refused the client secret", protocol.InvalidCredentials}, {"clientSecret", "old one", "has expired", protocol.InvalidCredentials},
			{"tenant", other, "no directory", protocol.InvalidCredentials}, {"client", other, "no application", protocol.InvalidCredentials}, {"subscription", other, "no such subscription", protocol.PermissionDenied},
			{"address", "http://example.com", "start with https", protocol.InvalidRequest}} {
			conn := signedIn()
			conn.Settings["address"] = c.connection.Settings["address"]
			if one.key == "clientSecret" {
				conn.Secrets = map[string]string{one.key: one.value}
			} else {
				conn.Settings[one.key] = one.value
			}
			if _, err := c.p.Call("connection.check", conn, struct{}{}, nil, 20*time.Second); !protocol.Is(err, one.code) || !strings.Contains(err.Error(), one.says) {
				t.Fatalf("%s: %v", one.says, err)
			}
		}
	})
}

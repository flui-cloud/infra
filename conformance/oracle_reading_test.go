package conformance

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

func TestOracleAddresses(t *testing.T) {
	t.Parallel()
	try := onOracle(t)
	fixed := func(p *contract.CreateServerParams) { p.PublicAddress = contract.FixedAddress }
	pair := func(c *oracleCase, second contract.PublicAddress) (a, b contract.Server, move contract.MoveAddressParams) {
		c.must("servers.create", lone("one", fixed), &a)
		c.must("servers.create", lone("two", func(p *contract.CreateServerParams) { p.PublicAddress = second }), &b)
		var l contract.AddressesResult
		c.told("addresses.list", contract.ListParams{Labels: contract.Labels{contract.LabelInstallation: home}}, &l)
		at := slices.IndexFunc(l.Addresses, func(x contract.FixedPublicAddress) bool { return x.Server == a.ID })
		if at < 0 || l.Addresses[at].IP != a.Addresses.Public4 {
			c.t.Fatalf("%+v", l)
		}
		return a, b, contract.MoveAddressParams{Ref: l.Addresses[at].Ref, Server: b.Ref}
	}
	for _, second := range []contract.PublicAddress{contract.NoAddress, "", contract.FixedAddress} {
		try("a fixed address moves to a server with address "+string(second), func(t *testing.T, c *oracleCase) {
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
			c.must("servers.delete", ref(a.Ref), nil)
			if len(c.cloud.Things()) < 2 {
				t.Fatalf("the address went with the server that had lost it: %v", c.cloud.Things())
			}
			c.must("servers.delete", ref(b.Ref), nil)
			c.expect(t, 0)
		})
	}
	try("a move cut short ends as asked", func(t *testing.T, c *oracleCase) {
		a, b, move := pair(c, "")
		other := map[string]contract.Ref{a.ID: b.Ref, b.ID: a.Ref}
		for n := 1; n <= 4; n++ {
			f := quickOracle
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
			if got.Addresses.Public4 != a.Addresses.Public4 || lost.Addresses.Public4 == "" {
				t.Fatalf("change %d: %+v %+v", n, got.Addresses, lost.Addresses)
			}
		}
	})
	try("an address on another server stays", func(t *testing.T, c *oracleCase) {
		a, b, move := pair(c, "")
		c.cloud.Edit("publicip", func(id string, f map[string]any) {
			if id == move.Ref.ID {
				f["freeformTags"].(map[string]any)["flui-server"] = b.ID
			}
		})
		c.must("servers.delete", ref(b.Ref), nil)
		var s contract.Server
		if c.told("servers.get", ref(a.Ref), &s); s.Addresses.Public4 != a.Addresses.Public4 {
			t.Fatalf("the address of a server that is still there was deleted: %+v", s.Addresses)
		}
	})
	try("an address stays in its region", func(t *testing.T, c *oracleCase) {
		_, _, move := pair(c, "")
		var n contract.Network
		c.must("networks.create", contract.CreateNetworkParams{Name: "far", Range: "10.1.0.0/16", Location: "eu-milan-1"}, &n)
		var far contract.Server
		c.must("servers.create", lone("far", func(p *contract.CreateServerParams) { p.Location, p.Networks = "eu-milan-1", in(n) }), &far)
		move.Server = far.Ref
		c.refused(protocol.InvalidRequest, "stays in its region", "addresses.move", move)
	})
	try("a fixed address leaves although the deletion was cut short", func(t *testing.T, c *oracleCase) {
		var s contract.Server
		c.must("servers.create", lone("one", fixed), &s)
		f := quickOracle
		f.HangAtWrite = 1
		c.cloud.SetFaults(f)
		c.until(t, c.p, NewRecord("servers.delete", home, "del", ref(s.Ref)), 1)
		c.p = c.start(t)
		c.must("servers.delete", ref(contract.Ref{ID: s.ID}), nil)
		c.expect(t, 0)
	})
}

func TestOracleReading(t *testing.T) {
	t.Parallel()
	try := onOracle(t)
	try("the account", func(t *testing.T, c *oracleCase) {
		var r contract.ConnectionReport
		c.told("connection.check", struct{}{}, &r)
		if !strings.HasPrefix(r.Account.Fingerprint, "oracle:") || strings.Contains(r.Account.Fingerprint, "ocid1") || r.Account.Label != "flui-test" || len(r.Locations) != 2 || r.Locations[0].Name != "Frankfurt" || len(r.Warnings) != 0 {
			t.Fatalf("%+v", r)
		}
	})
	try("machines and prices", func(t *testing.T, c *oracleCase) {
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
		arm, amd, five := one("VM.Standard.A1.Flex-2-12"), one("VM.Standard.E4.Flex-2-4"), one("VM.Standard.E5.Flex-4-8")
		if arm.Architecture != contract.ARM || arm.Offers[0].Hourly.Net != "0.03534" || !strings.Contains(arm.Description, "free") || amd.Offers[0].Hourly.Net != "0.02883" || len(amd.Offers) != 2 ||
			amd.Offers[0].Hourly.Currency != "EUR" || len(five.Offers) != 1 || !slices.Equal(five.Offers[0].Zones, []string{"eu-frankfurt-1-ad-2"}) || five.Offers[0].Hourly.Net != "0.07068" {
			t.Fatalf("%+v %+v %+v", arm.Offers[0].Hourly, amd.Offers[0].Hourly, five.Offers[0])
		}
		if one("VM.Standard3.Flex-2-4").Offers[0].Hourly != nil {
			t.Fatal("a price that is not in the list")
		}
		c.told("catalogue.machines", contract.MachinesParams{Location: "eu-frankfurt-1-ad-1"}, &l)
		if slices.ContainsFunc(l.Machines, func(m contract.Machine) bool { return strings.Contains(m.ID, "E5") }) {
			t.Fatalf("%+v", l)
		}
		var p contract.PricesResult
		c.told("catalogue.prices", contract.PricesParams{Location: "eu-frankfurt-1"}, &p)
		if p.VolumePerGbMonth.Net != "0.039525" || p.OutboundTrafficPer.Net != "0.007905" || p.AddressPerHour != nil {
			t.Fatalf("%+v", p)
		}
	})
	try("what there is a place for", func(t *testing.T, c *oracleCase) {
		look := func(place string, live bool) map[string]*bool {
			var l contract.MachinesResult
			c.told("catalogue.machines", contract.MachinesParams{Location: place, Live: live}, &l)
			out := map[string]*bool{}
			for _, m := range l.Machines {
				for _, o := range m.Offers {
					out[m.ID+" "+o.Location] = o.Available
				}
			}
			return out
		}
		const four, five = "VM.Standard.E4.Flex-2-4 eu-frankfurt-1", "VM.Standard.E5.Flex-2-4 eu-frankfurt-1"
		f := quickOracle
		f.Full = []string{"2"}
		c.cloud.SetFaults(f)
		if all := look("", true); all[four] == nil || !*all[four] || all[five] == nil || *all[five] || !*all["VM.Standard.E4.Flex-2-4 eu-milan-1"] {
			t.Fatalf("%v", all)
		}
		if all := look("eu-frankfurt-1-ad-2", true); *all[four] || *all[five] {
			t.Fatalf("%v", all)
		}
		if all := look("", false); all[four] != nil {
			t.Fatal("said without being asked")
		}
		f.NoRoom = true
		c.cloud.SetFaults(f)
		if all := look("", true); len(all) == 0 || all[four] != nil {
			t.Fatal("said without knowing")
		}
	})
	try("without prices", func(t *testing.T, c *oracleCase) {
		f := quickOracle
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
	try("a user that may not look", func(t *testing.T, c *oracleCase) {
		var s contract.Server
		c.must("servers.create", lone("one", nil), &s)
		f := quickOracle
		f.Blind = true
		c.cloud.SetFaults(f)
		for method, params := range map[string]any{"connection.check": struct{}{}, "servers.list": contract.ListParams{}, "servers.get": ref(s.Ref), "resources.find": contract.FindParams{Installation: home}} {
			if err := c.ask(method, params, nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "needs a policy") {
				t.Fatalf("%s: %v", method, err)
			}
		}
		_, err := NewRecord("servers.delete", home, "gone", ref(s.Ref)).Advance(c.p, c.connection, 20*time.Second)
		if err == nil {
			c.refused(protocol.PermissionDenied, "needs a policy", "servers.delete", ref(s.Ref))
		}
	})
	try("a user that may not see the regions", func(t *testing.T, c *oracleCase) {
		var s contract.Server
		c.must("servers.create", lone("one", nil), &s)
		f := quickOracle
		f.NoRegions = true
		c.cloud.SetFaults(f)
		c.p = c.start(t)
		for method, params := range map[string]any{"connection.check": struct{}{}, "servers.list": contract.ListParams{}, "resources.find": contract.FindParams{Installation: home}} {
			if err := c.ask(method, params, nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "inspect tenancies") {
				t.Fatalf("%s: %v", method, err)
			}
		}
	})
	try("a user that may not delete", func(t *testing.T, c *oracleCase) {
		var s contract.Server
		c.must("servers.create", oracleServer, &s)
		f := quickOracle
		f.NoDeleting = true
		c.cloud.SetFaults(f)
		c.refused(protocol.PermissionDenied, "needs a policy", "servers.delete", ref(s.Ref))
	})
	try("connections that cannot be", func(t *testing.T, c *oracleCase) {
		whole, key := c.connection.Settings["configuration"], c.connection.Secrets["privateKey"]
		for _, one := range []struct {
			says, configuration, key string
			code                     protocol.Code
		}{{"is missing", "", key, protocol.InvalidRequest}, {"no line \"user=\"", strings.Replace(whole, "user=", "person=", 1), key, protocol.InvalidRequest},
			{"region=", strings.Replace(whole, "region=", "region=somewhere/", 1), key, protocol.InvalidRequest}, {"needs the private key", whole, "", protocol.InvalidCredentials},
			{"is not the one of this configuration", strings.Replace(whole, "fingerprint=", "fingerprint=00:", 1), key, protocol.InvalidCredentials},
			{"refused the key", strings.Replace(whole, "aaaauserflui", "aaaasomebody", 1), key, protocol.InvalidCredentials}} {
			conn := *c.connection
			conn.Settings = map[string]string{"configuration": one.configuration, "address": c.connection.Settings["address"]}
			conn.Secrets = map[string]string{"privateKey": one.key}
			if _, err := c.p.Call("connection.check", &conn, struct{}{}, nil, 20*time.Second); !protocol.Is(err, one.code) || !strings.Contains(err.Error(), one.says) {
				t.Fatalf("%s: %v", one.says, err)
			}
		}
	})
}

package conformance

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakegoogle"
	"github.com/flui-cloud/infra/protocol"
)

func TestGoogleNetworks(t *testing.T) {
	t.Parallel()
	try := onGoogle(t)
	try("networks Google would refuse", func(t *testing.T, c *googleCase) {
		for says, change := range map[string]func(p *contract.CreateNetworkParams){
			"from /8 to /29": func(p *contract.CreateNetworkParams) { p.Range = "10.0.0.0/30" },
			"is not a range": func(p *contract.CreateNetworkParams) { p.Range = "10.0.0.1/16" },
			"is not inside":  func(p *contract.CreateNetworkParams) { p.Subnets = []contract.SubnetParams{{Range: "10.1.0.0/24"}} },
			"is not in europe-west4": func(p *contract.CreateNetworkParams) {
				p.Subnets = []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "europe-west8-a"}}
			},
			"has no zone europe-west4-x": func(p *contract.CreateNetworkParams) {
				p.Subnets = []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "europe-west4-x"}}
			},
			"is not a region": func(p *contract.CreateNetworkParams) { p.Location = "mars-1" },
			"needs a name":    func(p *contract.CreateNetworkParams) { p.Name = "" },
		} {
			p := googleNetwork
			change(&p)
			c.refused(protocol.InvalidRequest, says, "networks.create", p)
		}
		if c.cloud.Writes() != 0 {
			t.Fatal("something was made")
		}
	})
	try("only what Flui can use is listed", func(t *testing.T, c *googleCase) {
		var n contract.Network
		c.must("networks.create", googleNetwork, &n)
		var l contract.NetworksResult
		if c.told("networks.list", contract.ListParams{}, &l); len(l.Networks) != 2 {
			t.Fatalf("the network every project has is not one: %+v", l)
		}
		if c.told("networks.list", contract.ListParams{Labels: contract.Labels{contract.LabelInstallation: home}}, &l); len(l.Networks) != 1 || l.Networks[0].ID != n.ID {
			t.Fatalf("%+v", l)
		}
	})
	try("subnets come and go", func(t *testing.T, c *googleCase) {
		var n, now contract.Network
		c.must("networks.create", googleNetwork, &n)
		change := contract.ChangeSubnetParams{Ref: n.Ref, Subnet: contract.SubnetParams{Range: "10.0.3.0/24", Location: "europe-west4-c"}}
		c.must("networks.addSubnet", change, &now)
		if len(now.Subnets) != 3 || now.Subnets[2].Location != "europe-west4-c" {
			t.Fatalf("%+v", now)
		}
		c.must("networks.deleteSubnet", change, &now)
		if len(now.Subnets) != 2 {
			t.Fatalf("%+v", now)
		}
		c.must("servers.create", simple("one", func(p *contract.CreateServerParams) {
			p.Networks = []contract.ServerNetwork{{Ref: n.Ref, Subnet: "10.0.1.0/24"}}
		}), nil)
		change.Subnet.Range = "10.0.1.0/24"
		c.refused(protocol.Conflict, "still has a server", "networks.deleteSubnet", change)
		change.Subnet.Location = "europe-west8-a"
		c.refused(protocol.InvalidRequest, "This network is in europe-west4", "networks.addSubnet", change)
	})
	try("two names Google would see as one", func(t *testing.T, c *googleCase) {
		long := strings.Repeat("a very long name ", 6)
		for i := range 2 {
			p := googleNetwork
			p.Name = long + fmt.Sprint(i)
			var n contract.Network
			if c.must("networks.create", p, &n); n.Name != p.Name {
				t.Fatalf("%q", n.Name)
			}
		}
		p := googleNetwork
		p.Name = "123"
		c.must("networks.create", p, nil)
	})
	try("a zone that does not answer", func(t *testing.T, c *googleCase) {
		f := quickGoogle
		f.Unreached = "europe-west4-b"
		c.cloud.SetFaults(f)
		if err := c.ask("servers.list", contract.ListParams{}, nil); !protocol.Is(err, protocol.Unavailable) || !strings.Contains(err.Error(), "europe-west4-b") {
			t.Fatalf("a hole read as nothing there: %v", err)
		}
	})
}

func TestGoogleFirewalls(t *testing.T) {
	t.Parallel()
	try := onGoogle(t)
	ping := contract.Rule{Description: "Ping è qui", Direction: "in", Protocol: "icmp", Peers: []string{"0.0.0.0/0", "::/0"}}
	nodes := contract.Rule{Direction: "in", Protocol: "any", Peers: []string{"10.0.0.0/16", "10.0.0.7/16"}}
	some := contract.Rule{Description: "some", Direction: "in", Protocol: "udp", Port: "1000-2000", Peers: []string{"203.0.113.7"}}
	set := func(c *googleCase, f contract.Firewall, rules ...contract.Rule) contract.Firewall {
		c.must("firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: rules}, &f)
		return f
	}
	try("the rules read as they were given", func(t *testing.T, c *googleCase) {
		p := googleFirewall
		p.Rules = []contract.Rule{ssh, web, ping, nodes, some}
		var f contract.Firewall
		c.must("firewalls.create", p, &f)
		want := []string{"in any  [10.0.0.0/16]", "in icmp  [0.0.0.0/0 ::/0]", "in tcp 22 [198.51.100.7/32]", "in tcp 443 [0.0.0.0/0 ::/0]", "in udp 1000-2000 [203.0.113.7/32]"}
		got := []string{}
		for _, r := range f.Rules {
			got = append(got, fmt.Sprintf("%s %s %s %v", r.Direction, r.Protocol, r.Port, r.Peers))
		}
		if !slices.Equal(got, want) || f.Rules[1].Description != "Ping è qui" || f.Name != "fw-1" || f.Location != "europe-west4" {
			t.Fatalf("%q %+v", got, f)
		}
		before := c.cloud.Writes()
		if set(c, f, some, ping, nodes, web, ssh); c.cloud.Writes() != before {
			t.Fatal("it changed what was right already")
		}
		f = set(c, f, ssh)
		if calls := c.cloud.Calls[len(c.cloud.Calls)-1]; calls != "delete rule" || len(f.Rules) != 1 {
			t.Fatalf("%+v", f)
		}
		f = set(c, f, web)
		if last := c.cloud.Calls[len(c.cloud.Calls)-1]; last != "delete rule" || len(f.Rules) != 1 {
			t.Fatalf("it took away before adding: %v", c.cloud.Calls)
		}
		var l contract.FirewallsResult
		if c.told("firewalls.list", contract.ListParams{}, &l); len(l.Firewalls) != 1 {
			t.Fatalf("a rule is not a firewall: %+v", l)
		}
		c.must("firewalls.delete", ref(f.Ref), nil)
		c.must("firewalls.delete", ref(f.Ref), nil)
		c.expect(t, 0)
	})
	try("what goes out is closed only when a rule speaks of it", func(t *testing.T, c *googleCase) {
		var f contract.Firewall
		c.must("firewalls.create", googleFirewall, &f)
		shut := func() (n int) {
			c.cloud.Edit("firewalls", func(_ string, f fakegoogle.M) bool { return f["direction"] == "EGRESS" && f["denied"] != nil }, func(fakegoogle.M) { n++ })
			return n
		}
		if shut() != 1 || len(f.Rules) != 3 {
			t.Fatalf("%d %+v", shut(), f.Rules)
		}
		if f = set(c, f, ssh); shut() != 0 || len(f.Rules) != 1 {
			t.Fatalf("%d %+v", shut(), f.Rules)
		}
	})
	try("a rule changed by hand is put back", func(t *testing.T, c *googleCase) {
		var f contract.Firewall
		c.must("firewalls.create", googleFirewall, &f)
		of := func(port string) func(string, fakegoogle.M) bool {
			return func(_ string, f fakegoogle.M) bool { return strings.Contains(fmt.Sprint(f["allowed"]), port) }
		}
		c.cloud.Edit("firewalls", of("[22]"), func(f fakegoogle.M) { f["sourceRanges"] = []any{"0.0.0.0/0"} })
		c.cloud.Edit("firewalls", of("[443]"), func(f fakegoogle.M) { f["disabled"] = true })
		var seen contract.Firewall
		if c.told("firewalls.get", ref(f.Ref), &seen); len(seen.Rules) != 2 || seen.Rules[0].Peers[0] != "0.0.0.0/0" {
			t.Fatalf("%+v", seen)
		}
		seen = set(c, f, googleFirewall.Rules...)
		if fmt.Sprint(seen.Rules) != fmt.Sprint(f.Rules) {
			t.Fatalf("%+v", seen.Rules)
		}
	})
	try("a rule put back never goes away in between", func(t *testing.T, c *googleCase) {
		var f contract.Firewall
		rules := []contract.Rule{ssh, {Direction: "in", Protocol: "icmp", Peers: []string{"0.0.0.0/0", "::/0", "2001:db8::/32"}}}
		c.must("firewalls.create", contract.CreateFirewallParams{Name: "web", Network: &standing, Rules: rules}, &f)
		c.cloud.Edit("firewalls", func(name string, f fakegoogle.M) bool { return f["disabled"] != true }, func(f fakegoogle.M) { f["targetTags"] = []any{"web", "more"} })
		before := len(c.cloud.Calls)
		f = set(c, f, rules...)
		if calls := c.cloud.Calls[before:]; slices.Contains(calls, "delete rule") || slices.Contains(calls, "create rule") || len(calls) != 3 || len(f.Rules) != 2 || f.Rules[0].Protocol != "icmp" || len(f.Rules[0].Peers) != 3 {
			t.Fatalf("%v %+v", calls, f.Rules)
		}
		if f = set(c, f, rules...); len(c.cloud.Calls) != before+3 {
			t.Fatalf("it changed what was right already: %v", c.cloud.Calls[before:])
		}
	})
	try("a firewall named like the end of another", func(t *testing.T, c *googleCase) {
		var out, web contract.Firewall
		c.must("firewalls.create", contract.CreateFirewallParams{Name: "web-out", Network: &standing, Rules: []contract.Rule{ssh}}, &out)
		p := googleFirewall
		p.Name = "web"
		c.must("firewalls.create", p, &web)
		if c.told("firewalls.get", ref(out.Ref), &out); len(out.Rules) != 1 || len(web.Rules) != 3 {
			t.Fatalf("%+v %+v", out, web)
		}
		c.must("firewalls.delete", ref(web.Ref), nil)
		if c.told("firewalls.get", ref(out.Ref), &out); len(out.Rules) != 1 {
			t.Fatalf("%+v", out)
		}
	})
	try("a network with a firewall in it", func(t *testing.T, c *googleCase) {
		var f contract.Firewall
		c.must("firewalls.create", googleFirewall, &f)
		_, err := c.p.Call("networks.delete", c.connection, ref(standing), &protocol.Operation{Key: "gone", Installation: home, Attempt: 1}, 20*time.Second)
		if !protocol.Is(err, protocol.Conflict) || !strings.Contains(err.Error(), "The firewall fw-1 is still in the network") {
			t.Fatalf("%v", err)
		}
	})
	try("servers behind it", func(t *testing.T, c *googleCase) {
		var f, second contract.Firewall
		var s, far contract.Server
		var n contract.Network
		c.must("firewalls.create", googleFirewall, &f)
		p := googleFirewall
		p.Name = "fw-2"
		c.must("firewalls.create", p, &second)
		c.must("servers.create", simple("one", func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{second.Ref} }), &s)
		c.must("networks.create", googleNetwork, &n)
		c.must("servers.create", simple("far", func(p *contract.CreateServerParams) { p.Networks = in(n) }), &far)
		both := contract.FirewallServersParams{Ref: f.Ref, Servers: []contract.Ref{s.Ref}}
		for range 2 {
			c.must("firewalls.attach", both, &f)
		}
		c.told("firewalls.get", ref(second.Ref), &second)
		if !slices.Equal(f.Servers, []string{s.ID}) || !slices.Equal(second.Servers, []string{s.ID}) || c.cloud.Asked("tag server") != 1 {
			t.Fatalf("%+v %+v", f, second)
		}
		c.must("firewalls.detach", both, &f)
		c.told("firewalls.get", ref(second.Ref), &second)
		if len(f.Servers) != 0 || len(second.Servers) != 1 {
			t.Fatalf("%+v %+v", f, second)
		}
		c.refused(protocol.InvalidRequest, "in another network", "firewalls.attach", contract.FirewallServersParams{Ref: f.Ref, Servers: []contract.Ref{far.Ref}})
	})
	try("rules that cannot be", func(t *testing.T, c *googleCase) {
		for says, bad := range map[string]contract.Rule{"not a port": {Direction: "in", Protocol: "tcp", Port: "web", Peers: []string{"0.0.0.0/0"}},
			"for which addresses": {Direction: "in", Protocol: "tcp", Port: "80"}, "no rule for": {Direction: "in", Protocol: "gre", Peers: []string{"0.0.0.0/0"}},
			"what comes in or": {Direction: "up", Protocol: "tcp", Peers: []string{"0.0.0.0/0"}}, "not a range": {Direction: "in", Protocol: "tcp", Peers: []string{"everybody"}}} {
			c.refused(protocol.InvalidRequest, says, "firewalls.create", contract.CreateFirewallParams{Name: "bad", Network: &standing, Rules: []contract.Rule{bad}})
		}
		c.refused(protocol.InvalidRequest, "belongs to a private network", "firewalls.create", contract.CreateFirewallParams{Name: "bad"})
	})
}

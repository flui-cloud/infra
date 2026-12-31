package conformance

import (
	"fmt"
	"slices"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeoracle"
	"github.com/flui-cloud/infra/protocol"
)

func TestOracleNetworks(t *testing.T) {
	t.Parallel()
	try := onOracle(t)
	try("a network lets nobody in by itself, and reaches the internet", func(t *testing.T, c *oracleCase) {
		var n contract.Network
		p := oracleNetwork
		p.Subnets = nil
		c.must("networks.create", p, &n)
		if len(n.Subnets) != 1 || n.Subnets[0].Range != "10.0.0.0/16" {
			t.Fatalf("%+v", n)
		}
		door, routes := c.cloud.Body("change door"), c.cloud.Body("change routes")["routeRules"].([]any)
		in, away := door["ingressSecurityRules"].([]any), door["egressSecurityRules"].([]any)
		if len(in) != 1 || in[0].(map[string]any)["protocol"] != "1" || len(away) != 1 || len(routes) != 1 || routes[0].(map[string]any)["destination"] != "0.0.0.0/0" {
			t.Fatalf("%v %v", door, routes)
		}
	})
	try("subnets", func(t *testing.T, c *oracleCase) {
		var n contract.Network
		c.must("networks.create", oracleNetwork, &n)
		more := contract.ChangeSubnetParams{Ref: n.Ref, Subnet: contract.SubnetParams{Range: "10.0.3.0/24", Location: "eu-frankfurt-1-ad-2"}}
		for range 2 {
			if c.must("networks.addSubnet", more, &n); len(n.Subnets) != 3 || n.Subnets[2].Range != "10.0.3.0/24" {
				t.Fatalf("%+v", n)
			}
		}
		var s contract.Server
		c.must("servers.create", lone("one", func(p *contract.CreateServerParams) {
			p.Networks = []contract.ServerNetwork{{Ref: n.Ref, Subnet: "10.0.3.0/24"}}
		}), &s)
		c.refused(protocol.Conflict, "still has a server in this subnet", "networks.deleteSubnet", more)
		c.must("servers.delete", ref(s.Ref), nil)
		for range 2 {
			if c.must("networks.deleteSubnet", more, &n); len(n.Subnets) != 2 {
				t.Fatalf("%+v", n)
			}
		}
		more.Subnet = contract.SubnetParams{Range: "10.0.4.0/24", Location: "eu-milan-1"}
		c.refused(protocol.InvalidRequest, "eu-milan-1 is not", "networks.addSubnet", more)
		var l contract.NetworksResult
		if c.told("networks.list", contract.ListParams{Labels: contract.Labels{"flui-cluster-id": "c 1/é&=]"}}, &l); len(l.Networks) != 1 || len(l.Networks[0].Subnets) != 2 {
			t.Fatalf("%+v", l)
		}
	})
	try("networks that cannot be", func(t *testing.T, c *oracleCase) {
		for says, p := range map[string]contract.CreateNetworkParams{"needs a name": {Range: "10.0.0.0/16", Location: "eu-milan-1"}, "from /16 to /30": {Name: "a", Range: "10.0.0.0/8", Location: "eu-milan-1"},
			"is not a range": {Name: "a", Range: "10.0.0.1/16", Location: "eu-milan-1"}, "is not inside": {Name: "a", Range: "10.0.0.0/16", Location: "eu-milan-1", Subnets: []contract.SubnetParams{{Range: "10.1.0.0/24"}}},
			"is in one region": {Name: "a", Range: "10.0.0.0/16", Location: "eu-milan-1", Subnets: []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "eu-frankfurt-1"}}},
			"not a region":     {Name: "a", Range: "10.0.0.0/16"}} {
			c.refused(protocol.InvalidRequest, says, "networks.create", p)
		}
		c.must("networks.create", oracleNetwork, nil)
		c.refused(protocol.Conflict, "already there", "networks.create", oracleNetwork)
	})
	try("something else going on is waited for", func(t *testing.T, c *oracleCase) {
		f := quickOracle
		busy := fakeoracle.Failure{Status: 409, Code: "IncorrectState", Message: "The Vcn is in the state UPDATING"}
		f.Refused = map[string][]fakeoracle.Failure{"create subnet": {busy, busy}, "create gateway": {busy}, "change routes": {busy}, "create server": {busy}, "attach volume": {busy}, "delete volume": {busy}, "delete subnet": {busy}}
		c.cloud.SetFaults(f)
		net := c.must("networks.create", oracleNetwork, nil)
		made := c.must("servers.create", oracleServer, nil)
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: made.Resources}, nil)
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: net.Resources}, nil)
		c.expect(t, 0)
	})
}

func many(n int) []contract.Rule {
	out := []contract.Rule{}
	for i := range n {
		out = append(out, contract.Rule{Description: "many", Direction: "in", Protocol: "tcp", Port: fmt.Sprint(1000 + i), Peers: []string{"0.0.0.0/0"}})
	}
	return out
}

func withIPv6(c *oracleCase) {
	c.cloud.Edit("vcn", func(_ string, n fakeoracle.M) { n["ipv6CidrBlocks"] = []any{"2603:c020::/56"} })
}

func TestOracleFirewalls(t *testing.T) {
	t.Parallel()
	try := onOracle(t)
	set := func(c *oracleCase, f contract.Firewall, rules ...contract.Rule) contract.Firewall {
		c.must("firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: rules}, &f)
		return f
	}
	try("rules for IPv6 only where the network has it", func(t *testing.T, c *oracleCase) {
		var f contract.Firewall
		c.must("firewalls.create", oracleFirewall, &f)
		if f = set(c, f, web); len(f.Rules) != 1 || !slices.Equal(f.Rules[0].Peers, []string{"0.0.0.0/0"}) {
			t.Fatalf("%+v", f.Rules)
		}
		withIPv6(c)
		if f = set(c, f, web); len(f.Rules) != 1 || len(f.Rules[0].Peers) != 2 {
			t.Fatalf("%+v", f.Rules)
		}
	})
	try("rules are read as they were written", func(t *testing.T, c *oracleCase) {
		var f contract.Firewall
		withIPv6(c)
		c.must("firewalls.create", oracleFirewall, &f)
		ping := contract.Rule{Description: "ping", Direction: "in", Protocol: "icmp", Peers: []string{"0.0.0.0/0", "::/0"}}
		dns := contract.Rule{Description: "dns", Direction: "in", Protocol: "udp", Port: "53-54", Peers: []string{"10.0.0.7/8"}}
		all := contract.Rule{Description: "inside", Direction: "in", Protocol: "any", Peers: []string{"10.0.0.0/16"}}
		f = set(c, f, ssh, web, out, ping, dns, all)
		if len(f.Rules) != 5 || f.Rules[0].Protocol != "any" || f.Rules[1].Protocol != "icmp" || len(f.Rules[1].Peers) != 2 || f.Rules[2].Port != "22" || f.Rules[2].Description != "ssh" ||
			f.Rules[4].Port != "53-54" || f.Rules[4].Peers[0] != "10.0.0.0/8" {
			t.Fatalf("%+v", f.Rules)
		}
		before := len(c.cloud.Calls)
		if set(c, f, ssh, web, out, ping, dns, all); len(c.cloud.Calls) != before {
			t.Fatalf("it changed what was right already: %v", c.cloud.Calls[before:])
		}
		renamed := ssh
		renamed.Description = "ssh from home"
		f = set(c, f, renamed)
		if calls := c.cloud.Calls[before:]; !slices.Equal(calls, []string{"remove rules", "change rules"}) || len(f.Rules) != 1 || f.Rules[0].Description != "ssh from home" {
			t.Fatalf("%v %+v", calls, f.Rules)
		}
	})
	try("more rules than one call takes", func(t *testing.T, c *oracleCase) {
		var f contract.Firewall
		c.must("firewalls.create", oracleFirewall, &f)
		if f = set(c, f, many(120)...); len(f.Rules) != 120 {
			t.Fatalf("%d", len(f.Rules))
		}
		other := many(120)
		for i := range other {
			other[i].Protocol = "udp"
		}
		if f = set(c, f, other...); len(f.Rules) != 120 || f.Rules[0].Protocol != "udp" {
			t.Fatalf("%d %+v", len(f.Rules), f.Rules[0])
		}
		c.refused(protocol.InvalidRequest, "a firewall takes 120", "firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: many(121)})
		if f = set(c, f); len(f.Rules) != 0 {
			t.Fatalf("%+v", f.Rules)
		}
	})
	try("what somebody else opened is closed again", func(t *testing.T, c *oracleCase) {
		var f contract.Firewall
		c.must("firewalls.create", oracleFirewall, &f)
		first := true
		c.cloud.Edit("rule", func(_ string, one fakeoracle.M) {
			if first {
				one["rule"].(fakeoracle.M)["source"] = "0.0.0.0/0"
			}
			first = false
		})
		if f = set(c, f, ssh, web); len(f.Rules) != 2 || len(f.Rules[0].Peers) != 1 || f.Rules[0].Peers[0] == "0.0.0.0/0" {
			t.Fatalf("%+v", f.Rules)
		}
	})
	try("servers behind it", func(t *testing.T, c *oracleCase) {
		var f, second contract.Firewall
		var s, far contract.Server
		var n contract.Network
		c.must("firewalls.create", oracleFirewall, &f)
		p := oracleFirewall
		p.Name = "fw-2"
		c.must("firewalls.create", p, &second)
		c.must("servers.create", lone("one", func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{second.Ref} }), &s)
		c.must("networks.create", oracleNetwork, &n)
		c.must("servers.create", lone("far", func(p *contract.CreateServerParams) { p.Networks = in(n) }), &far)
		both := contract.FirewallServersParams{Ref: f.Ref, Servers: []contract.Ref{s.Ref}}
		for range 2 {
			c.must("firewalls.attach", both, &f)
		}
		c.told("firewalls.get", ref(second.Ref), &second)
		if !slices.Equal(f.Servers, []string{s.ID}) || !slices.Equal(second.Servers, []string{s.ID}) || c.cloud.Asked("change card") != 1 {
			t.Fatalf("%+v %+v", f, second)
		}
		c.refused(protocol.InvalidRequest, "in another network", "firewalls.attach", contract.FirewallServersParams{Ref: f.Ref, Servers: []contract.Ref{far.Ref}})
		c.must("firewalls.detach", both, &f)
		c.must("firewalls.detach", contract.FirewallServersParams{Ref: second.Ref, Servers: []contract.Ref{s.Ref}}, &second)
		if len(f.Servers) != 0 || len(second.Servers) != 0 {
			t.Fatalf("%+v %+v", f, second)
		}
		for range 2 {
			c.must("firewalls.delete", ref(f.Ref), nil)
		}
		c.must("servers.delete", ref(s.Ref), nil)
		c.must("firewalls.detach", contract.FirewallServersParams{Ref: second.Ref, Servers: []contract.Ref{s.Ref}}, nil)
	})
	try("rules that cannot be", func(t *testing.T, c *oracleCase) {
		for says, bad := range map[string]contract.Rule{"not a port": {Direction: "in", Protocol: "tcp", Port: "web", Peers: []string{"0.0.0.0/0"}},
			"for which addresses": {Direction: "in", Protocol: "tcp", Port: "80"}, "no rule for": {Direction: "in", Protocol: "gre", Peers: []string{"0.0.0.0/0"}},
			"cannot limit what goes out": {Direction: "out", Protocol: "tcp", Port: "443", Peers: []string{"0.0.0.0/0"}}, "cannot limit": {Direction: "out", Protocol: "tcp", Peers: []string{"10.0.0.0/8"}},
			"what comes in or": {Direction: "up", Protocol: "tcp", Peers: []string{"0.0.0.0/0"}}, "not a range": {Direction: "in", Protocol: "tcp", Peers: []string{"everybody"}}} {
			c.refused(protocol.InvalidRequest, says, "firewalls.create", contract.CreateFirewallParams{Name: "bad", Network: &oracleStanding, Rules: []contract.Rule{bad}})
		}
		c.refused(protocol.InvalidRequest, "belongs to a private network", "firewalls.create", contract.CreateFirewallParams{Name: "bad"})
	})
}

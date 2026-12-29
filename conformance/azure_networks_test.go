package conformance

import (
	"slices"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeazure"
	"github.com/flui-cloud/infra/protocol"
)

func TestAzureNetworks(t *testing.T) {
	t.Parallel()
	try := onAzure(t)
	try("a network lends no address of its own", func(t *testing.T, c *azureCase) {
		var n contract.Network
		p := azureNetwork
		p.Subnets = nil
		if c.must("networks.create", p, &n); len(n.Subnets) != 1 || n.Subnets[0].Range != "10.0.0.0/16" {
			t.Fatalf("%+v", n)
		}
		sent := c.cloud.Body("put virtualNetworks")["properties"].(fakeazure.M)["subnets"].([]any)
		if len(sent) != 1 || sent[0].(fakeazure.M)["properties"].(fakeazure.M)["defaultOutboundAccess"] != false {
			t.Fatalf("%v", sent)
		}
	})
	try("subnets", func(t *testing.T, c *azureCase) {
		var n contract.Network
		c.must("networks.create", azureNetwork, &n)
		more := contract.ChangeSubnetParams{Ref: n.Ref, Subnet: contract.SubnetParams{Range: "10.0.3.0/24", Location: "italynorth-2"}}
		for range 2 {
			if c.must("networks.addSubnet", more, &n); len(n.Subnets) != 3 || n.Subnets[2].Range != "10.0.3.0/24" {
				t.Fatalf("%+v", n)
			}
		}
		var s contract.Server
		c.must("servers.create", unadorned("one", func(p *contract.CreateServerParams) {
			p.Networks = []contract.ServerNetwork{{Ref: n.Ref, Subnet: "10.0.3.0/24"}}
		}), &s)
		c.refused(protocol.Conflict, "still has a server in this subnet", "networks.deleteSubnet", more)
		c.must("servers.delete", ref(s.Ref), nil)
		for range 2 {
			if c.must("networks.deleteSubnet", more, &n); len(n.Subnets) != 2 {
				t.Fatalf("%+v", n)
			}
		}
		more.Subnet = contract.SubnetParams{Range: "10.0.4.0/24", Location: "westeurope"}
		c.refused(protocol.InvalidRequest, "westeurope is not", "networks.addSubnet", more)
		more.Subnet = contract.SubnetParams{Range: "10.9.4.0/24"}
		c.refused(protocol.InvalidRequest, "is not inside", "networks.addSubnet", more)
		more.Subnet.Range = "10.0.2.0/25"
		c.refused(protocol.InvalidRequest, "overlaps", "networks.addSubnet", more)
		var l contract.NetworksResult
		if c.told("networks.list", contract.ListParams{Labels: contract.Labels{"flui-cluster-id": "c 1/é&=]"}}, &l); len(l.Networks) != 1 || len(l.Networks[0].Subnets) != 2 {
			t.Fatalf("%+v", l)
		}
	})
	try("a network somebody locked", func(t *testing.T, c *azureCase) {
		var n contract.Network
		c.must("networks.create", azureNetwork, &n)
		f := quickAzure
		f.Refused = map[string][]fakeazure.Failure{"delete virtualNetworks": {{Status: 409, Code: "ScopeLocked", Message: "The scope cannot perform delete operation because following scope(s) are locked. Please remove the lock and try again."}}}
		c.cloud.SetFaults(f)
		c.refused(protocol.Conflict, "remove the lock", "networks.delete", ref(n.Ref))
		c.must("networks.delete", ref(n.Ref), nil)
	})
	try("networks that cannot be", func(t *testing.T, c *azureCase) {
		for says, p := range map[string]contract.CreateNetworkParams{"needs a name": {Range: "10.0.0.0/16", Location: "italynorth"}, "from /8 to /29": {Name: "a", Range: "10.0.0.0/30", Location: "italynorth"},
			"is not a range": {Name: "a", Range: "10.0.0.1/16", Location: "italynorth"}, "is not inside": {Name: "a", Range: "10.0.0.0/16", Location: "italynorth", Subnets: []contract.SubnetParams{{Range: "10.1.0.0/24"}}},
			"addresses of another": {Name: "a", Range: "10.0.0.0/16", Location: "italynorth", Subnets: []contract.SubnetParams{{Range: "10.0.0.0/20"}, {Range: "10.0.1.0/24"}}},
			"is in one region":     {Name: "a", Range: "10.0.0.0/16", Location: "italynorth", Subnets: []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "westeurope"}}},
			"not a region":         {Name: "a", Range: "10.0.0.0/16"}} {
			c.refused(protocol.InvalidRequest, says, "networks.create", p)
		}
		c.must("networks.create", azureNetwork, nil)
		c.refused(protocol.Conflict, "already there", "networks.create", azureNetwork)
	})
}

func TestAzureFirewalls(t *testing.T) {
	t.Parallel()
	try := onAzure(t)
	set := func(c *azureCase, f contract.Firewall, rules ...contract.Rule) contract.Firewall {
		f = contract.Firewall{Ref: f.Ref}
		c.must("firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: rules}, &f)
		return f
	}
	try("rules are read as they were written", func(t *testing.T, c *azureCase) {
		var f contract.Firewall
		c.must("firewalls.create", azureFirewall, &f)
		ping := contract.Rule{Description: "ping", Direction: "in", Protocol: "icmp", Peers: []string{"0.0.0.0/0", "::/0"}}
		dns := contract.Rule{Description: "dns", Direction: "in", Protocol: "udp", Port: "53-54", Peers: []string{"10.0.0.7/8"}}
		all := contract.Rule{Description: "inside", Direction: "in", Protocol: "any", Peers: []string{"10.0.0.0/16"}}
		f = set(c, f, ssh, web, out, ping, dns, all)
		if len(f.Rules) != 6 || f.Rules[0].Protocol != "any" || f.Rules[1].Protocol != "icmp" || !slices.Equal(f.Rules[1].Peers, []string{"0.0.0.0/0"}) || f.Rules[2].Port != "22" || f.Rules[2].Description != "ssh" ||
			f.Rules[4].Port != "53-54" || f.Rules[4].Peers[0] != "10.0.0.0/8" || f.Rules[5].Direction != "out" {
			t.Fatalf("%+v", f.Rules)
		}
		before := len(c.cloud.Calls)
		if set(c, f, all, dns, ssh, web, out, ping); len(c.cloud.Calls) != before {
			t.Fatalf("it changed what was right already: %v", c.cloud.Calls[before:])
		}
		renamed := ssh
		renamed.Description = "ssh from home"
		if f = set(c, f, renamed); len(c.cloud.Calls) != before+1 || len(f.Rules) != 1 || f.Rules[0].Description != "ssh from home" {
			t.Fatalf("%v %+v", c.cloud.Calls[before:], f.Rules)
		}
		if f = set(c, f); len(f.Rules) != 0 {
			t.Fatalf("%+v", f.Rules)
		}
	})
	try("what no rule opens is closed", func(t *testing.T, c *azureCase) {
		var f contract.Firewall
		c.must("firewalls.create", azureFirewall, &f)
		shut := func() (in, out bool) {
			for _, one := range c.cloud.Body("put networkSecurityGroups")["properties"].(fakeazure.M)["securityRules"].([]any) {
				r := one.(fakeazure.M)["properties"].(fakeazure.M)
				if r["access"] == "Deny" && r["priority"] == 4096.0 && r["protocol"] == "*" && r["sourceAddressPrefix"] == "*" && r["destinationAddressPrefix"] == "*" {
					in, out = in || r["direction"] == "Inbound", out || r["direction"] == "Outbound"
				}
			}
			return in, out
		}
		if in, out := shut(); !in || !out {
			t.Fatal("a rule on what goes out leaves the rest open")
		}
		set(c, f, ssh)
		if in, out := shut(); !in || out {
			t.Fatal("without rules on what goes out everything can")
		}
	})
	try("many rules, and too many", func(t *testing.T, c *azureCase) {
		var f contract.Firewall
		c.must("firewalls.create", azureFirewall, &f)
		if f = set(c, f, many(990)...); len(f.Rules) != 990 {
			t.Fatalf("%d", len(f.Rules))
		}
		c.refused(protocol.InvalidRequest, "a firewall takes 990", "firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: many(991)})
	})
	try("what somebody else opened is closed again", func(t *testing.T, c *azureCase) {
		var f contract.Firewall
		c.must("firewalls.create", azureFirewall, &f)
		c.cloud.Edit("Microsoft.Network/networkSecurityGroups", "fw-1", func(f fakeazure.M) {
			p := f["properties"].(fakeazure.M)
			p["securityRules"] = append(p["securityRules"].([]any), fakeazure.M{"name": "mine", "properties": fakeazure.M{"access": "Allow", "direction": "Inbound", "priority": 99.0, "protocol": "Tcp",
				"sourceAddressPrefix": "Internet", "sourcePortRange": "*", "destinationAddressPrefix": "*", "destinationPortRanges": []any{"1-10", "20"}}})
		})
		before := len(c.cloud.Calls)
		if f = set(c, f, azureFirewall.Rules...); len(f.Rules) != 3 || len(c.cloud.Calls) != before+1 {
			t.Fatalf("%+v", f.Rules)
		}
	})
	try("a change Azure gave up on is asked again", func(t *testing.T, c *azureCase) {
		var f contract.Firewall
		var s contract.Server
		c.must("firewalls.create", azureFirewall, &f)
		c.must("servers.create", unadorned("one", nil), &s)
		faults := quickAzure
		faults.Broken = map[string]int{"microsoft.network/networksecuritygroups": 1, "microsoft.network/networkinterfaces": 2}
		c.cloud.SetFaults(faults)
		before := len(c.cloud.Calls)
		set(c, f, ssh)
		one := contract.FirewallServersParams{Ref: f.Ref, Servers: []contract.Ref{s.Ref}}
		if c.must("firewalls.attach", one, &f); len(f.Servers) != 1 || len(c.cloud.Calls) != before+5 {
			t.Fatalf("%+v %v", f, c.cloud.Calls[before:])
		}
		faults.Broken["microsoft.network/networkinterfaces"] = 1
		c.cloud.SetFaults(faults)
		before = len(c.cloud.Calls)
		f = contract.Firewall{Ref: f.Ref}
		if c.must("firewalls.detach", one, &f); len(f.Servers) != 0 || len(c.cloud.Calls) != before+2 {
			t.Fatalf("%+v %v", f, c.cloud.Calls[before:])
		}
	})
	try("servers behind it", func(t *testing.T, c *azureCase) {
		var f, second contract.Firewall
		var s, far contract.Server
		var n contract.Network
		c.must("firewalls.create", azureFirewall, &f)
		p := azureFirewall
		p.Name = "fw-2"
		c.must("firewalls.create", p, &second)
		c.must("servers.create", unadorned("one", func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{second.Ref} }), &s)
		c.must("networks.create", contract.CreateNetworkParams{Name: "far", Range: "10.1.0.0/16", Location: "westeurope"}, &n)
		c.must("servers.create", unadorned("far", func(p *contract.CreateServerParams) { p.Networks, p.Location = in(n), "westeurope" }), &far)
		one := contract.FirewallServersParams{Ref: f.Ref, Servers: []contract.Ref{s.Ref}}
		c.refused(protocol.Conflict, "already behind the firewall fw-2", "firewalls.attach", one)
		c.must("firewalls.detach", contract.FirewallServersParams{Ref: second.Ref, Servers: []contract.Ref{s.Ref}}, &second)
		before := len(c.cloud.Calls)
		for range 2 {
			c.must("firewalls.attach", one, &f)
		}
		var now contract.Server
		c.told("servers.get", ref(s.Ref), &now)
		if !slices.Equal(f.Servers, []string{s.ID}) || len(c.cloud.Calls) != before+1 || now.Addresses.Public4 != s.Addresses.Public4 || now.Addresses.Private[0] != s.Addresses.Private[0] {
			t.Fatalf("%+v %+v", f, now.Addresses)
		}
		c.refused(protocol.InvalidRequest, "is in westeurope and the firewall in italynorth", "firewalls.attach", contract.FirewallServersParams{Ref: f.Ref, Servers: []contract.Ref{far.Ref}})
		c.must("firewalls.detach", one, &f)
		c.must("servers.delete", ref(s.Ref), nil)
		c.must("firewalls.detach", one, nil)
		for range 2 {
			c.must("firewalls.delete", ref(f.Ref), nil)
		}
	})
	try("rules that cannot be", func(t *testing.T, c *azureCase) {
		for says, bad := range map[string]contract.Rule{"not a port": {Direction: "in", Protocol: "tcp", Port: "web", Peers: []string{"0.0.0.0/0"}},
			"for which addresses": {Direction: "in", Protocol: "tcp", Port: "80"}, "no rule for": {Direction: "in", Protocol: "gre", Peers: []string{"0.0.0.0/0"}},
			"what comes in or": {Direction: "up", Protocol: "tcp", Peers: []string{"0.0.0.0/0"}}, "not a range": {Direction: "in", Protocol: "tcp", Peers: []string{"everybody"}}} {
			c.refused(protocol.InvalidRequest, says, "firewalls.create", contract.CreateFirewallParams{Name: "bad", Network: &azureStanding, Rules: []contract.Rule{bad}})
		}
		c.refused(protocol.InvalidRequest, "a firewall is in a region", "firewalls.create", contract.CreateFirewallParams{Name: "bad"})
	})
}

package conformance

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

func TestAWSNetworks(t *testing.T) {
	t.Parallel()
	try := onAWS(t)
	try("a network reaches the internet", func(t *testing.T, c *awsCase) {
		n := network(c)
		if n.Location != "eu-south-1" || len(n.Subnets) != 2 || n.Subnets[0].Location != "eu-south-1a" || n.Subnets[0].Gateway != "10.0.1.1" || n.CreatedAt == nil || n.Name != "net-1" {
			t.Fatalf("%+v", n)
		}
		if c.cloud.Asked("AttachInternetGateway") != 1 || c.cloud.Form("CreateRoute").Get("DestinationCidrBlock") != "0.0.0.0/0" {
			t.Fatal("no way out")
		}
		var l contract.NetworksResult
		c.told("networks.list", contract.ListParams{}, &l)
		if len(l.Networks) != 1 || l.Networks[0].ID != n.ID {
			t.Fatalf("%+v", l)
		}
	})
	try("a network is whole when it is said to be done", func(t *testing.T, c *awsCase) {
		f := quickAWS
		f.Hidden = 150 * time.Millisecond
		c.cloud.SetFaults(f)
		if n := network(c); len(n.Subnets) != 2 {
			t.Fatalf("%+v", n)
		}
	})
	try("networks AWS would refuse", func(t *testing.T, c *awsCase) {
		for says, change := range map[string]func(p *contract.CreateNetworkParams){
			"from /16 to /28": func(p *contract.CreateNetworkParams) { p.Range = "10.0.0.0/8" },
			"is not inside":   func(p *contract.CreateNetworkParams) { p.Subnets = []contract.SubnetParams{{Range: "10.1.0.0/24"}} },
			"is not in eu-south-1": func(p *contract.CreateNetworkParams) {
				p.Subnets = []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "us-east-1a"}}
			},
			"is not a region": func(p *contract.CreateNetworkParams) { p.Location = "mars-1" },
		} {
			p := awsNetwork
			change(&p)
			c.refused(protocol.InvalidRequest, says, "networks.create", p)
		}
		if c.cloud.Writes() != 0 {
			t.Fatal("something was made")
		}
	})
	try("subnets come and go", func(t *testing.T, c *awsCase) {
		n := network(c)
		change := contract.ChangeSubnetParams{Ref: n.Ref, Subnet: contract.SubnetParams{Range: "10.0.3.0/24", Location: "eu-south-1c"}}
		var out contract.Network
		c.must("networks.addSubnet", change, &out)
		if len(out.Subnets) != 3 || out.Subnets[2].Location != "eu-south-1c" {
			t.Fatalf("%+v", out)
		}
		c.must("networks.deleteSubnet", change, &out)
		if len(out.Subnets) != 2 {
			t.Fatalf("%+v", out)
		}
		c.must("servers.create", within(n), nil)
		change.Subnet.Range = "10.0.1.0/24"
		c.refused(protocol.Conflict, "still has a server", "networks.deleteSubnet", change)
	})
	try("a network in use stays whole", func(t *testing.T, c *awsCase) {
		n := network(c)
		var s contract.Server
		c.must("servers.create", within(n), &s)
		r := NewRecord("networks.delete", home, "del", contract.RefParams{Ref: n.Ref})
		if _, err := r.Advance(c.p, c.connection, 20*time.Second); !protocol.Is(err, protocol.Conflict) {
			t.Fatalf("%v", err)
		}
		if got := c.cloud.Things(); len(got) != 5 {
			t.Fatalf("%v", got)
		}
		c.must("servers.delete", contract.RefParams{Ref: contract.Ref{ID: s.ID}}, nil)
		c.must("networks.delete", contract.RefParams{Ref: contract.Ref{ID: n.Location + "/" + n.ID}}, nil)
		c.expect(t, 0)
	})
	try("firewalls", func(t *testing.T, c *awsCase) {
		n := network(c)
		web := contract.Rule{Description: "Web è qui", Direction: "in", Protocol: "tcp", Port: "80", Peers: []string{"0.0.0.0/0", "::/0"}}
		ssh := contract.Rule{Description: "SSH", Direction: "in", Protocol: "tcp", Port: "22", Peers: []string{"203.0.113.7"}}
		ping := contract.Rule{Description: "Ping", Direction: "in", Protocol: "icmp", Peers: []string{"0.0.0.0/0", "::/0"}}
		nodes := contract.Rule{Direction: "in", Protocol: "udp", Port: "1000-2000", Peers: []string{"10.0.0.0/16"}}
		p := contract.CreateFirewallParams{Name: "wall", Network: &n.Ref, Rules: []contract.Rule{web, ssh, nodes, ping}}
		var f contract.Firewall
		c.must("firewalls.create", p, &f)
		if len(f.Rules) != 4 || f.Rules[0].Protocol != "icmp" || len(f.Rules[0].Peers) != 2 || f.Rules[1].Port != "22" || f.Rules[1].Peers[0] != "203.0.113.7/32" ||
			f.Rules[2].Description != "Web   qui" || len(f.Rules[2].Peers) != 2 || f.Rules[3].Port != "1000-2000" {
			t.Fatalf("%+v", f.Rules)
		}
		s := within(n)
		s.Firewalls = []contract.Ref{f.Ref}
		var server contract.Server
		c.must("servers.create", s, &server)
		var l contract.FirewallsResult
		c.told("firewalls.list", contract.ListParams{Labels: contract.Labels{contract.LabelInstallation: home}}, &l)
		if len(l.Firewalls) != 1 || !slices.Equal(l.Firewalls[0].Servers, []string{server.ID}) {
			t.Fatalf("%+v", l)
		}
		out := contract.Rule{Direction: "out", Protocol: "any", Peers: []string{"0.0.0.0/0", "::/0"}}
		every := contract.Rule{Direction: "in", Protocol: "tcp", Port: "any", Peers: []string{"10.0.0.0/16"}}
		c.must("firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: []contract.Rule{every, out}}, &f)
		if len(f.Rules) != 2 || f.Rules[0].Port != "any" || len(f.Rules[1].Peers) != 2 {
			t.Fatalf("%+v", f.Rules)
		}
		c.must("firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: []contract.Rule{every}}, &f)
		if len(f.Rules) != 1 {
			t.Fatalf("%+v", f.Rules)
		}
		c.must("firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: []contract.Rule{ssh, out}}, &f)
		if len(f.Rules) != 2 || f.Rules[1].Direction != "out" || f.Rules[1].Protocol != "any" {
			t.Fatalf("%+v", f.Rules)
		}
		if last := c.cloud.Calls[len(c.cloud.Calls)-1]; !strings.HasPrefix(last, "Revoke") {
			t.Fatalf("it took away before adding: %v", c.cloud.Calls)
		}
		ssh.Description = "SSH from the office"
		c.must("firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: []contract.Rule{ssh, out}}, &f)
		if len(f.Rules) != 2 || f.Rules[0].Description != ssh.Description {
			t.Fatalf("%+v", f.Rules)
		}
		c.refused(protocol.Conflict, "still protects a server", "firewalls.delete", contract.RefParams{Ref: f.Ref})
		servers := contract.FirewallServersParams{Ref: f.Ref, Servers: []contract.Ref{server.Ref}}
		c.must("firewalls.detach", servers, &f)
		if len(f.Servers) != 0 {
			t.Fatalf("%+v", f)
		}
		c.must("firewalls.attach", servers, &f)
		if len(f.Servers) != 1 {
			t.Fatalf("%+v", f)
		}
		c.must("servers.delete", contract.RefParams{Ref: server.Ref}, nil)
		c.must("firewalls.delete", contract.RefParams{Ref: f.Ref}, nil)
		c.expect(t, 4)
		for says, bad := range map[string]contract.Rule{"not a port": {Direction: "in", Protocol: "tcp", Port: "web", Peers: []string{"0.0.0.0/0"}},
			"for which addresses": {Direction: "in", Protocol: "tcp", Port: "80"}, "no rule for": {Direction: "in", Protocol: "gre", Peers: []string{"0.0.0.0/0"}}} {
			c.refused(protocol.InvalidRequest, says, "firewalls.create", contract.CreateFirewallParams{Name: "bad", Network: &n.Ref, Rules: []contract.Rule{bad}})
		}
		c.refused(protocol.InvalidRequest, "belongs to a private network", "firewalls.create", contract.CreateFirewallParams{Name: "bad"})
	})
}

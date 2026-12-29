package conformance

import (
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakevultr"
	"github.com/flui-cloud/infra/protocol"
)

func TestVultrServers(t *testing.T) {
	t.Parallel()
	try := onVultr(t)
	try("a whole server", func(t *testing.T, c *vultrCase) {
		var n contract.Network
		c.must("networks.create", vultrNetwork, &n)
		if n.Range != "10.0.0.0/16" || n.Name != "net-1" || n.Labels["flui-cluster-id"] != "c 1/é]" || n.Labels[contract.LabelManagedBy] != contract.ManagedByFlui {
			t.Fatalf("%+v", n)
		}
		var f contract.Firewall
		c.must("firewalls.create", vultrFirewall, &f)
		var s contract.Server
		p := vultrServer
		p.Networks, p.Firewalls = []contract.ServerNetwork{{Ref: n.Ref}}, []contract.Ref{f.Ref}
		made := c.must("servers.create", p, &s)
		if s.Status != contract.ServerRunning || s.Addresses.Public4 != "203.0.113.10" || len(s.Addresses.Private) != 1 || s.Addresses.Private[0].Network != n.ID ||
			len(s.Volumes) != 2 || s.Labels["flui-cluster-id"] != "c1" || !strings.HasPrefix(s.Volumes[0].Device, "/dev/disk/by-id/virtio-ams-") {
			t.Fatalf("%+v", s)
		}
		sent := c.cloud.Body("create server")
		script, _ := base64.StdEncoding.DecodeString(sent["user_data"].(string))
		if sent["backups"] != "disabled" || sent["os_id"] != 2284.0 || !strings.HasPrefix(string(script), "#!/bin/bash\n") ||
			!strings.Contains(string(script), "ufw --force disable") || !strings.HasSuffix(string(script), "\necho hello\n") {
			t.Fatalf("%v\n%s", sent, script)
		}
		if kind := c.cloud.Body("create volume")["block_type"]; kind != "high_perf" {
			t.Fatal(kind)
		}
		_, err := NewRecord("networks.delete", home, "early", ref(n.Ref)).Advance(c.p, c.connection, 20*time.Second)
		if !protocol.Is(err, protocol.Conflict) || c.cloud.Asked("delete network") != 0 {
			t.Fatalf("a server would have lost its network: %v", err)
		}
		c.refused(protocol.Conflict, "open to everybody", "firewalls.delete", ref(f.Ref))
		c.refused(protocol.Conflict, "still in use", "volumes.delete", ref(s.Volumes[0].Ref))
		c.must("servers.delete", ref(s.Ref), nil)
		c.expect(t, 4)
		c.must("volumes.delete", ref(s.Volumes[0].Ref), nil)
		c.must("networks.delete", ref(n.Ref), nil)
		c.must("firewalls.delete", ref(f.Ref), nil)
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: made.Resources}, nil)
		c.expect(t, 0)
	})
	try("what Vultr cannot do is said before anything is made", func(t *testing.T, c *vultrCase) {
		var n contract.Network
		c.must("networks.create", vultrNetwork, &n)
		empty := contract.Ref{ID: c.cloud.Add("firewalls", fakevultr.M{"description": "by hand"})}
		for says, change := range map[string]func(p *contract.CreateServerParams){
			"not a machine":     func(p *contract.CreateServerParams) { p.Machine = "vcg-a16-2c-8g-2vram" },
			"not offered in":    func(p *contract.CreateServerParams) { p.Machine, p.Location = "voc-g-2c-8gb-50s-amd", "fra" },
			"cannot be made":    func(p *contract.CreateServerParams) { p.DiskGb = 100 },
			"is not offered at": func(p *contract.CreateServerParams) { p.Image.Version = "26" },
			"same region": func(p *contract.CreateServerParams) {
				p.Location, p.Networks = "fra", []contract.ServerNetwork{{Ref: n.Ref}}
			},
			"has no rules": func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{empty} },
			"one for the shell": func(p *contract.CreateServerParams) {
				p.Bootstrap = &contract.Bootstrap{Script: "#!/usr/bin/python3\n"}
			},
			"too long": func(p *contract.CreateServerParams) {
				p.Bootstrap = &contract.Bootstrap{Script: "#!/bin/sh\n" + noise(40000)}
			},
			"address it is born": func(p *contract.CreateServerParams) { p.PublicAddress = contract.FixedAddress },
			"at least 10 GB": func(p *contract.CreateServerParams) {
				p.Volumes = []contract.VolumeToCreate{{Role: "a", Name: "a", SizeGb: 5}}
			},
		} {
			c.refused(protocol.InvalidRequest, says, "servers.create", bare(change))
		}
		c.refused(protocol.InvalidRequest, "too long for Vultr", "networks.create",
			contract.CreateNetworkParams{Name: strings.Repeat("n", 250), Range: "10.0.0.0/16", Location: "ams"})
		c.refused(protocol.InvalidRequest, "private range", "networks.create", contract.CreateNetworkParams{Name: "x", Range: "8.8.0.0/16", Location: "ams"})
	})
	try("a limit of the account", func(t *testing.T, c *vultrCase) {
		for i := range 5 {
			c.cloud.Add("vpcs", fakevultr.M{"region": "ams", "description": fmt.Sprint(i)})
		}
		c.refused(protocol.Quota, "maximum number of VPC", "networks.create", vultrNetwork)
	})
	try("no room", func(t *testing.T, c *vultrCase) {
		c.cloud.SetFaults(fakevultr.Faults{Refused: map[string][]string{"create server": {"Server add failed: This plan is currently unavailable", "Location is sold out"}}})
		for range 2 {
			c.refused(protocol.Capacity, "no room", "servers.create", bare(nil))
		}
	})
	try("a volume refused for a moment", func(t *testing.T, c *vultrCase) {
		c.cloud.SetFaults(fakevultr.Faults{Refused: map[string][]string{"attach volume": {"Unable to attach: server is locked", "Invalid instance"}, "delete volume": {"Volume is pending"}}})
		made := c.must("servers.create", vultrServer, nil)
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: made.Resources}, nil)
		c.expect(t, 0)
	})
	try("one key asked for by many at once", func(t *testing.T, c *vultrCase) {
		k := vultrServer.SSHKeys[0]
		var all sync.WaitGroup
		for range 8 {
			all.Go(func() {
				if err := c.ask("sshKeys.ensure", contract.EnsureSSHKeyParams{Name: k.Name, PublicKey: k.PublicKey}, nil); err != nil {
					t.Error(err)
				}
			})
		}
		if all.Wait(); c.cloud.Asked("create key") != 1 {
			t.Fatalf("made %d times", c.cloud.Asked("create key"))
		}
	})
	try("power", func(t *testing.T, c *vultrCase) {
		var s contract.Server
		c.must("servers.create", bare(nil), &s)
		for _, step := range []struct {
			to   string
			want contract.ServerStatus
		}{{"off", contract.ServerStopped}, {"off", contract.ServerStopped}, {"on", contract.ServerRunning}, {"reboot", contract.ServerRunning}} {
			if c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: step.to}, &s); s.Status != step.want {
				t.Fatalf("%s: %s", step.to, s.Status)
			}
		}
		script, _ := base64.StdEncoding.DecodeString(c.cloud.Body("create server")["user_data"].(string))
		if strings.Contains(string(script), "ufw") {
			t.Fatalf("nothing stands in front of this server: %s", script)
		}
		if c.cloud.Asked("halt server") != 1 || c.cloud.Asked("start server") != 1 {
			t.Fatal("asked more than needed")
		}
		var u contract.Traffic
		if c.told("usage.traffic", ref(s.Ref), &u); u.OutboundBytes != 200 || u.InboundBytes != 100 || u.IncludedBytes != 1<<40 {
			t.Fatalf("%+v", u)
		}
		var at contract.ConsoleURL
		if c.told("console.url", ref(s.Ref), &at); !strings.HasPrefix(at.URL, "https://") {
			t.Fatalf("%+v", at)
		}
	})
	try("volumes", func(t *testing.T, c *vultrCase) {
		var s contract.Server
		c.must("servers.create", vultrServer, &s)
		var v contract.Volume
		if c.must("volumes.expand", contract.ExpandVolumeParams{Ref: s.Volumes[0].Ref, SizeGb: 30}, &v); v.SizeGb != 30 || v.Server != s.ID {
			t.Fatalf("%+v", v)
		}
		one := v.Ref
		v = contract.Volume{}
		if c.must("volumes.detach", ref(one), &v); v.Server != "" || v.Device != "" {
			t.Fatalf("%+v", v)
		}
		var l contract.VolumesResult
		if c.told("volumes.list", contract.ListParams{Labels: contract.Labels{contract.LabelRole: "data"}}, &l); len(l.Volumes) != 1 || l.Volumes[0].Name != "node-1-data" {
			t.Fatalf("%+v", l)
		}
	})
}

func TestVultrFirewall(t *testing.T) {
	t.Parallel()
	try := onVultr(t)
	create := func(c *vultrCase, rules ...contract.Rule) contract.Firewall {
		var f contract.Firewall
		c.must("firewalls.create", contract.CreateFirewallParams{Name: "fw", Rules: rules}, &f)
		return f
	}
	try("the door is never without a rule", func(t *testing.T, c *vultrCase) {
		f := create(c, ssh, web, out)
		var s contract.Server
		c.must("servers.create", bare(func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{f.Ref} }), &s)
		moved := ssh
		moved.Peers = []string{"198.51.100.8"}
		c.cloud.SetFaults(fakevultr.Faults{})
		first := len(c.cloud.Calls)
		c.must("firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: []contract.Rule{moved, web, out}}, &f)
		if done := c.cloud.Calls[first:]; len(done) != 2 || done[0] != "create rule" || done[1] != "delete rule" {
			t.Fatalf("%v", done)
		}
		if len(f.Rules) != 2 || len(f.Servers) != 1 {
			t.Fatalf("%+v", f)
		}
		if c.must("firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: nil}, &f); len(f.Rules) != 0 || len(c.cloud.Rules(f.ID)) != 1 {
			t.Fatalf("no rules at all let everything in: %+v", f)
		}
	})
	try("a full firewall changes all its rules", func(t *testing.T, c *vultrCase) {
		ranges := func(start string) contract.Rule {
			r := ssh
			r.Peers = nil
			for i := range 50 {
				r.Peers = append(r.Peers, fmt.Sprintf("%s.%d", start, i))
			}
			return r
		}
		f := create(c, ranges("198.51.100"))
		c.must("firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: []contract.Rule{ranges("203.0.113")}}, &f)
		if len(c.cloud.Rules(f.ID)) != 50 || strings.Contains(fmt.Sprint(f.Rules), "198.51.100") {
			t.Fatalf("%+v", f.Rules)
		}
	})
	try("ranges of ports", func(t *testing.T, c *vultrCase) {
		many := contract.Rule{Description: "many", Direction: "in", Protocol: "udp", Port: "30000-32767", Peers: []string{"10.1.2.3/8"}}
		ping := contract.Rule{Description: "ping", Direction: "in", Protocol: "icmp", Peers: []string{"0.0.0.0/0"}}
		all := contract.Rule{Description: "all", Direction: "in", Protocol: "tcp", Port: "any", Peers: []string{"10.0.0.0/8"}}
		f := create(c, many, ping, all)
		if sent := c.cloud.Rules(f.ID); len(sent) != 3 || len(f.Rules) != 3 {
			t.Fatalf("%v", sent)
		}
		for _, r := range f.Rules {
			if r.Protocol == "udp" && (r.Port != "30000-32767" || r.Peers[0] != "10.0.0.0/8") || r.Protocol == "icmp" && r.Port != "" ||
				r.Protocol == "tcp" && r.Port != "any" {
				t.Fatalf("%+v", r)
			}
		}
	})
	try("what cannot be said", func(t *testing.T, c *vultrCase) {
		narrow := out
		narrow.Port = "443"
		c.refused(protocol.InvalidRequest, "goes out", "firewalls.create", contract.CreateFirewallParams{Name: "a", Rules: []contract.Rule{narrow}})
		odd := web
		odd.Protocol = "any"
		c.refused(protocol.InvalidRequest, "no rule for", "firewalls.create", contract.CreateFirewallParams{Name: "a", Rules: []contract.Rule{odd}})
		crowd := ssh
		crowd.Peers = nil
		for i := range 60 {
			crowd.Peers = append(crowd.Peers, fmt.Sprintf("198.51.100.%d", i))
		}
		f := create(c, web)
		c.refused(protocol.InvalidRequest, "takes 50", "firewalls.setRules", contract.SetRulesParams{Ref: f.Ref, Rules: []contract.Rule{crowd}})
	})
	try("on and off a server", func(t *testing.T, c *vultrCase) {
		f := create(c, web)
		var other contract.Firewall
		c.must("firewalls.create", contract.CreateFirewallParams{Name: "other", Rules: []contract.Rule{ssh}}, &other)
		var s contract.Server
		c.must("servers.create", bare(nil), &s)
		both := contract.FirewallServersParams{Ref: f.Ref, Servers: []contract.Ref{s.Ref}}
		if c.must("firewalls.attach", both, &f); len(f.Servers) != 1 {
			t.Fatalf("%+v", f)
		}
		c.refused(protocol.Conflict, "another firewall", "firewalls.attach", contract.FirewallServersParams{Ref: other.Ref, Servers: []contract.Ref{s.Ref}})
		if c.told("servers.get", ref(s.Ref), &s); s.Labels["flui-cluster-id"] != "c1" {
			t.Fatalf("the server lost its tags: %+v", s.Labels)
		}
		if c.must("firewalls.detach", both, &f); len(f.Servers) != 0 {
			t.Fatalf("%+v", f)
		}
		empty := contract.Ref{ID: c.cloud.Add("firewalls", fakevultr.M{"description": "by hand"})}
		c.refused(protocol.Conflict, "let everything in", "firewalls.attach", contract.FirewallServersParams{Ref: empty, Servers: []contract.Ref{s.Ref}})
	})
	try("cleaning leaves a firewall that protects somebody else", func(t *testing.T, c *vultrCase) {
		var f contract.Firewall
		made := c.must("firewalls.create", vultrFirewall, &f)
		id := c.cloud.Add("instances", fakevultr.M{"label": "theirs", "region": "ams", "plan": "vc2-1c-1gb", "tags": []any{}, "firewall_group_id": f.ID})
		r := NewRecord("resources.delete", home, "clean", contract.DeleteResourcesParams{Resources: made.Resources})
		for range 20 {
			if o, err := r.Advance(c.p, c.connection, 20*time.Second); err != nil || o.State != contract.Running {
				t.Fatalf("%v %v", o, err)
			}
		}
		if c.cloud.Asked("delete firewall") != 0 {
			t.Fatal(id + " was left open")
		}
	})
}

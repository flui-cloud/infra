package conformance

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

func TestAWSServers(t *testing.T) {
	t.Parallel()
	try := onAWS(t)
	try("a server in a network", func(t *testing.T, c *awsCase) {
		n := network(c)
		p := within(n)
		p.Machine, p.Zone, p.Volumes = "m7i.large", "eu-south-1b", awsServer.Volumes
		var s contract.Server
		c.must("servers.create", p, &s)
		if s.Zone != "eu-south-1b" || s.Addresses.Public4 == "" || s.Addresses.Public4Survives || s.Addresses.Private[0].Network != n.ID || s.InitialUser != "ubuntu" ||
			s.Labels[contract.LabelInstallation] != home || s.Labels["Name"] != "" {
			t.Fatalf("%+v", s)
		}
		if v := s.Volumes[0]; v.Device != "/dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_"+strings.ReplaceAll(v.ID, "-", "") || v.Role != "shared" || v.SizeGb != 20 {
			t.Fatalf("%+v", v)
		}
		f := c.cloud.Form("RunInstances")
		if f.Get("MetadataOptions.HttpTokens") != "required" || f.Get("ImageId") != "ami-1" || f.Get("BlockDeviceMapping.1.Ebs.VolumeSize") != "40" {
			t.Fatalf("%v", f)
		}
		var read contract.Server
		c.told("servers.get", contract.RefParams{Ref: contract.Ref{ID: s.ID}}, &read)
		if len(read.Volumes) != 2 || read.Volumes[0].Role == "" || read.Volumes[0].SizeGb == 0 {
			t.Fatalf("%+v", read)
		}
	})
	try("only a server that keeps a disk is closed before it goes", func(t *testing.T, c *awsCase) {
		n := network(c)
		for _, disks := range [][]contract.VolumeToCreate{nil, awsServer.Volumes} {
			p := within(n)
			p.Name, p.Volumes = fmt.Sprintf("goes-%d", len(disks)), disks
			var s contract.Server
			c.must("servers.create", p, &s)
			c.must("servers.delete", contract.RefParams{Ref: s.Ref}, nil)
			if got, want := c.cloud.Form("TerminateInstances").Get("SkipOsShutdown"), fmt.Sprint(len(disks) == 0); got != want {
				t.Fatalf("with %d disks: %q, not %q", len(disks), got, want)
			}
		}
	})
	try("what cannot be made is refused before anything is", func(t *testing.T, c *awsCase) {
		n := network(c)
		before := c.cloud.Writes()
		for says, change := range map[string]func(p *contract.CreateServerParams){
			"is not offered in eu-south-1.": func(p *contract.CreateServerParams) { p.Machine, p.Zone = "x9.huge", "" },
			"more than one zone":            func(p *contract.CreateServerParams) { p.Zone = "" },
			"is not offered in eu-south-1c": func(p *contract.CreateServerParams) { p.Machine, p.Zone = "m7i.large", "eu-south-1c" },
			"The network is in eu-south-1a": func(p *contract.CreateServerParams) { p.Zone = "eu-south-1c" },
			"ubuntu 18.04 is not offered":   func(p *contract.CreateServerParams) { p.Image.Version = "18.04" },
			"The disk needs at least 8 GB":  func(p *contract.CreateServerParams) { p.DiskGb = 4 },
			"is in one network":             func(p *contract.CreateServerParams) { p.Networks = nil },
			"one SSH key":                   func(p *contract.CreateServerParams) { p.SSHKeys = append(p.SSHKeys, p.SSHKeys...) },
			"has to start with #!":          func(p *contract.CreateServerParams) { p.Bootstrap = &contract.Bootstrap{Script: "echo"} },
			"in the same region":            func(p *contract.CreateServerParams) { p.Location, p.Zone = "us-east-1", "" },
			"even compressed":               func(p *contract.CreateServerParams) { p.Bootstrap = &contract.Bootstrap{Script: "#!" + noise(40000)} },
		} {
			p := within(n)
			change(&p)
			c.refused(protocol.InvalidRequest, says, "servers.create", p)
		}
		if c.cloud.Writes() != before {
			t.Fatal("something was made")
		}
	})
	try("a long script travels compressed", func(t *testing.T, c *awsCase) {
		p := plain
		p.Bootstrap = &contract.Bootstrap{Script: "#!/bin/bash\n" + strings.Repeat("echo the same line again\n", 2000)}
		c.must("servers.create", p, nil)
		// H4s is how compressed data starts once encoded.
		if sent := c.cloud.Form("RunInstances").Get("UserData"); !strings.HasPrefix(sent, "H4s") || len(sent) > 16384 {
			t.Fatalf("%d bytes: %.10s", len(sent), sent)
		}
	})
	try("no room", func(t *testing.T, c *awsCase) {
		f := quickAWS
		f.NoRoom = true
		c.cloud.SetFaults(f)
		o := c.refused(protocol.Capacity, "no room", "servers.create", plain)
		c.clean(t, c.p, o.Resources)
	})
	try("the same server again after it was deleted", func(t *testing.T, c *awsCase) {
		p := awsServer
		var last string
		for range 3 {
			o := c.finish(t, c.p, NewRecord("servers.create", home, "same", p))
			if o.State != contract.Done || o.Resources[1].ID == last {
				t.Fatalf("%v %+v", o.Error, o.Resources)
			}
			last = o.Resources[1].ID
			c.clean(t, c.p, o.Resources)
		}
	})
	try("only a volume went", func(t *testing.T, c *awsCase) {
		o := c.finish(t, c.p, NewRecord("servers.create", home, "same", awsServer))
		var s contract.Server
		if err := json.Unmarshal(o.Value, &s); err != nil {
			t.Fatal(err)
		}
		ref := contract.RefParams{Ref: s.Volumes[0].Ref}
		c.must("volumes.detach", ref, nil)
		c.must("volumes.delete", ref, nil)
		if o = c.finish(t, c.p, NewRecord("servers.create", home, "same", awsServer)); o.State != contract.Done {
			t.Fatalf("%v", o.Error)
		}
		c.expect(t, 4)
	})
	try("the same server again with another size", func(t *testing.T, c *awsCase) {
		p := plain
		o := c.finish(t, c.p, NewRecord("servers.create", home, "same", p))
		c.clean(t, c.p, o.Resources)
		p.Machine, p.Zone = "m7i.large", "eu-south-1b"
		if o = c.finish(t, c.p, NewRecord("servers.create", home, "same", p)); o.State != contract.Done {
			t.Fatalf("%v", o.Error)
		}
		c.expect(t, 1)
	})
	try("a server AWS does not show yet is waited for", func(t *testing.T, c *awsCase) {
		f := quickAWS
		f.Hidden = 700 * time.Millisecond
		c.cloud.SetFaults(f)
		c.must("servers.create", plain, nil)
		c.expect(t, 1)
	})
	try("what a server needs is seconds old", func(t *testing.T, c *awsCase) {
		f := quickAWS
		f.Apart = 400 * time.Millisecond
		c.cloud.SetFaults(f)
		n := network(c)
		p := within(n)
		c.must("servers.create", p, nil)
		var wall contract.Firewall
		c.must("firewalls.create", contract.CreateFirewallParams{Name: "wall", Network: &n.Ref}, &wall)
		p.Name, p.Firewalls = "node-2", []contract.Ref{wall.Ref}
		c.must("servers.create", p, nil)
	})
	try("volumes", func(t *testing.T, c *awsCase) {
		var s contract.Server
		p := awsServer
		p.Volumes = p.Volumes[:1]
		c.must("servers.create", p, &s)
		ref := contract.RefParams{Ref: contract.Ref{ID: "eu-south-1/" + s.Volumes[0].ID}}
		var v contract.Volume
		c.told("volumes.get", ref, &v)
		if v.Server != s.ID || v.Device != s.Volumes[0].Device || v.SizeGb != 20 || v.Name != "node-1-shared" {
			t.Fatalf("%+v", v)
		}
		c.must("volumes.expand", contract.ExpandVolumeParams{Ref: ref.Ref, SizeGb: 30}, &v)
		if v.SizeGb != 30 {
			t.Fatalf("%+v", v)
		}
		c.refused(protocol.Conflict, "in use", "volumes.delete", ref)
		c.must("volumes.detach", ref, &v)
		c.must("volumes.delete", ref, nil)
		c.must("volumes.delete", ref, nil)
		var l contract.VolumesResult
		c.told("volumes.list", contract.ListParams{}, &l)
		if len(l.Volumes) != 0 {
			t.Fatalf("%+v", l)
		}
	})
}

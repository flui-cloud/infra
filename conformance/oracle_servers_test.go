package conformance

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeoracle"
	"github.com/flui-cloud/infra/protocol"
)

type oracleCase = bench[*fakeoracle.Cloud]

var quickOracle = fakeoracle.Faults{Ready: 20 * time.Millisecond}

func onOracle(t *testing.T) func(name string, f func(t *testing.T, c *oracleCase)) {
	path := build(t, "flui-provider-oracle", hastyOracle)
	return func(name string, f func(t *testing.T, c *oracleCase)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cloud, conn := oracleAccount(t)
			s := Subject{Path: path, connection: conn, world: oracleWorld{cloud}}
			cloud.SetFaults(quickOracle)
			f(t, &oracleCase{Subject: s, t: t, cloud: cloud, p: s.start(t)})
		})
	}
}

// lone is a server with nothing beside it.
func lone(name string, change func(p *contract.CreateServerParams)) contract.CreateServerParams {
	p := oracleServer
	p.Name, p.Volumes, p.PublicAddress = name, nil, ""
	if change != nil {
		change(&p)
	}
	return p
}

func unpacked(t *testing.T, text any) string {
	raw, _ := base64.StdEncoding.DecodeString(text.(string))
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(z)
	return string(out)
}

func TestOracleServers(t *testing.T) {
	t.Parallel()
	try := onOracle(t)
	try("a whole server", func(t *testing.T, c *oracleCase) {
		var n contract.Network
		c.must("networks.create", oracleNetwork, &n)
		if n.Location != "eu-frankfurt-1" || n.Range != "10.0.0.0/16" || n.Name != "Net 1" || len(n.Subnets) != 2 || n.Subnets[0].Location != "eu-frankfurt-1" ||
			n.Subnets[0].Gateway != "10.0.1.1" || n.Labels["flui-cluster-id"] != "c 1/é&=]" || len(n.Labels) != 5 || n.CreatedAt == nil {
			t.Fatalf("%+v", n)
		}
		var f contract.Firewall
		wall := oracleFirewall
		wall.Network = &n.Ref
		c.must("firewalls.create", wall, &f)
		var s contract.Server
		p := oracleServer
		p.Networks, p.Firewalls = in(n), []contract.Ref{f.Ref}
		made := c.must("servers.create", p, &s)
		if s.Name != "Node 1" || s.Zone != "eu-frankfurt-1-ad-1" || s.Location != "eu-frankfurt-1" || s.Machine != oracleServer.Machine || s.Status != contract.ServerRunning ||
			s.Addresses.Public4 == "" || !s.Addresses.Public4Survives || s.Addresses.Private[0].Network != n.ID || s.InitialUser != "ubuntu" || s.Labels["Loud"] != "YES" || s.Labels[contract.LabelInstallation] != home {
			t.Fatalf("%+v", s)
		}
		if a, b := s.Volumes[0], s.Volumes[1]; a.Device != "/dev/oracleoci/oraclevdb" || a.Role != "shared" || a.SizeGb != 60 || b.Device != "/dev/oracleoci/oraclevdc" {
			t.Fatalf("%+v", s.Volumes)
		}
		sent := c.cloud.Body("create server")
		told := sent["metadata"].(map[string]any)
		script := unpacked(t, told["user_data"])
		if !strings.HasPrefix(script, "#!/bin/bash\nif [ -f /etc/iptables/rules.v4 ]") || !strings.HasSuffix(script, "\nfi\necho hello\n") || told["ssh_authorized_keys"] != "ssh-ed25519 AAAAC3Nza flui" ||
			sent["instanceOptions"].(map[string]any)["areLegacyImdsEndpointsDisabled"] != true || strings.Contains(sent["sourceDetails"].(map[string]any)["imageId"].(string), "minimal") ||
			!strings.Contains(sent["sourceDetails"].(map[string]any)["imageId"].(string), "2026-11-01") {
			t.Fatalf("%v %s", sent, script)
		}
		var read contract.Firewall
		if c.told("firewalls.get", ref(f.Ref), &read); !slices.Equal(read.Servers, []string{s.ID}) {
			t.Fatalf("%+v", read)
		}
		_, err := NewRecord("networks.delete", home, "early", ref(n.Ref)).Advance(c.p, c.connection, 20*time.Second)
		if !protocol.Is(err, protocol.Conflict) || c.cloud.Asked("delete subnet") != 0 {
			t.Fatalf("a server would have lost its network: %v", err)
		}
		c.refused(protocol.Conflict, "still protects a server", "firewalls.delete", ref(f.Ref))
		c.refused(protocol.Conflict, "still in use", "volumes.delete", ref(s.Volumes[0].Ref))
		for range 2 {
			c.must("servers.delete", ref(s.Ref), nil)
		}
		c.expect(t, 7)
		_, err = NewRecord("networks.delete", home, "walled", ref(n.Ref)).Advance(c.p, c.connection, 20*time.Second)
		if !protocol.Is(err, protocol.Conflict) || !strings.Contains(err.Error(), "firewall fw-1") {
			t.Fatalf("%v", err)
		}
		c.must("volumes.delete", ref(s.Volumes[0].Ref), nil)
		c.must("firewalls.delete", ref(f.Ref), nil)
		c.must("networks.delete", ref(n.Ref), nil)
		c.must("networks.delete", ref(n.Ref), nil)
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: made.Resources}, nil)
		c.expect(t, 0)
	})
	try("what cannot be made is refused before anything is", func(t *testing.T, c *oracleCase) {
		var n, far contract.Network
		c.must("networks.create", oracleNetwork, &n)
		c.must("networks.create", contract.CreateNetworkParams{Name: "far", Range: "10.1.0.0/16", Location: "eu-milan-1"}, &far)
		var f contract.Firewall
		c.must("firewalls.create", oracleFirewall, &f)
		for says, change := range map[string]func(p *contract.CreateServerParams){
			"is not a machine of Oracle Cloud":         func(p *contract.CreateServerParams) { p.Machine = "x9-huge" },
			"is not a machine of Oracle":               func(p *contract.CreateServerParams) { p.Machine = "VM.Standard.E9.Flex-2-4" },
			"2 vCPU for each core":                     func(p *contract.CreateServerParams) { p.Machine = "VM.Standard.E4.Flex-3-4" },
			"cannot be made":                           func(p *contract.CreateServerParams) { p.Machine = "VM.Standard.E4.Flex-2-65" },
			"is not offered in eu-frankfurt-1 to this": func(p *contract.CreateServerParams) { p.Machine = "VM.Standard.E6.Flex-2-4" },
			"is not offered in eu-frankfurt-1-ad-1.": func(p *contract.CreateServerParams) {
				p.Machine, p.Zone = "VM.Standard.E5.Flex-2-4", "eu-frankfurt-1-ad-1"
			},
			"has no zone eu-frankfurt-1-ad-7": func(p *contract.CreateServerParams) { p.Zone = "eu-frankfurt-1-ad-7" },
			"is not in eu-frankfurt-1.":       func(p *contract.CreateServerParams) { p.Zone = "eu-milan-1-ad-1" },
			"The network is in eu-milan-1":    func(p *contract.CreateServerParams) { p.Networks = in(far) },
			"has no such subnet":              func(p *contract.CreateServerParams) { p.Networks[0].Subnet = "10.7.0.0/24" },
			"ubuntu 18.04 is not offered":     func(p *contract.CreateServerParams) { p.Image.Version = "18.04" },
			"debian is not offered":           func(p *contract.CreateServerParams) { p.Image.OS = "debian" },
			"A disk at Oracle Cloud has":      func(p *contract.CreateServerParams) { p.DiskGb = 40 },
			"is in one network":               func(p *contract.CreateServerParams) { p.Networks = nil },
			"has to be one for the shell": func(p *contract.CreateServerParams) {
				p.Bootstrap = &contract.Bootstrap{Script: "#!/usr/bin/python3\n"}
			},
			"too long for Oracle Cloud by": func(p *contract.CreateServerParams) {
				p.Bootstrap = &contract.Bootstrap{Script: "#!/bin/sh\n" + noise(60000)}
			},
			"has no public address, or a": func(p *contract.CreateServerParams) { p.PublicAddress = "always" },
			"A volume at Oracle Cloud has": func(p *contract.CreateServerParams) {
				p.Volumes = []contract.VolumeToCreate{{Role: "a", Name: "a", SizeGb: 20}}
			},
			"is in another network than the server": func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{f.Ref} },
			"One of the firewalls is not at Oracle": func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{{ID: "12"}} },
			"There is no such network": func(p *contract.CreateServerParams) {
				p.Networks[0] = contract.ServerNetwork{Ref: contract.Ref{ID: "12"}}
			},
			"is not a region this account": func(p *contract.CreateServerParams) { p.Location = "us-ashburn-1" },
			"too long for this provider":   func(p *contract.CreateServerParams) { p.Labels = contract.Labels{"x": strings.Repeat("x", 3000)} },
		} {
			c.refused(protocol.InvalidRequest, says, "servers.create", lone("node", func(p *contract.CreateServerParams) {
				p.Networks = in(n)
				change(p)
			}))
		}
		if c.cloud.Asked("create server")+c.cloud.Asked("create address")+c.cloud.Asked("create volume") != 0 {
			t.Fatal("something was made")
		}
	})
	try("a zone without room", func(t *testing.T, c *oracleCase) {
		f := quickOracle
		f.Full = []string{"1", "2"}
		c.cloud.SetFaults(f)
		var s contract.Server
		c.must("servers.create", lone("one", func(p *contract.CreateServerParams) { p.Volumes = oracleServer.Volumes }), &s)
		if s.Zone != "eu-frankfurt-1-ad-3" || len(s.Volumes) != 2 {
			t.Fatalf("%+v", s)
		}
		c.refused(protocol.Capacity, "no room", "servers.create", lone("two", func(p *contract.CreateServerParams) { p.Zone = "eu-frankfurt-1-ad-2" }))
		f.Full = []string{"1", "2", "3"}
		c.cloud.SetFaults(f)
		c.refused(protocol.Capacity, "no room", "servers.create", lone("three", nil))
		f.Full, f.TakenBack = nil, 1
		c.cloud.SetFaults(f)
		c.refused(protocol.Capacity, "took the server back", "servers.create", lone("four", nil))
		full := fakeoracle.Failure{Status: 400, Code: "LimitExceeded", Message: "The following service limits were exceeded: standard-a1-core-count in " + fakeoracle.Tenancy}
		f.TakenBack, f.Refused = 0, map[string][]fakeoracle.Failure{"create server": {full, full, full}}
		c.cloud.SetFaults(f)
		o := c.finish(t, c.p, NewRecord("servers.create", home, "quota", lone("five", nil)))
		if o.State != contract.Failed || o.Error.Code != protocol.Quota || !strings.Contains(o.Error.Limit, "standard-a1-core-count") || strings.Contains(o.Error.Error()+o.Error.Provider.Message, "ocid1") {
			t.Fatalf("%+v", o.Error)
		}
	})
	try("asked to slow down", func(t *testing.T, c *oracleCase) {
		var s contract.Server
		slow := make([]fakeoracle.Failure, 24)
		for i := range slow {
			slow[i] = fakeoracle.Failure{Status: 429, Code: "TooManyRequests", Message: "Too many requests for the tenant"}
		}
		f := quickOracle
		f.Refused = map[string][]fakeoracle.Failure{"create server": slices.Clone(slow), "power": slices.Clone(slow),
			"change volume": append(slices.Clone(slow), fakeoracle.Failure{Status: 409, Code: "IncorrectState", Message: "x"})}
		c.cloud.SetFaults(f)
		c.must("servers.create", oracleServer, &s)
		for _, to := range []string{"off", "on", "reboot"} {
			c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: to}, nil)
		}
		var v contract.Volume
		if c.must("volumes.expand", contract.ExpandVolumeParams{Ref: s.Volumes[0].Ref, SizeGb: 90}, &v); v.SizeGb != 90 || c.cloud.Asked("create server") != 1 || c.cloud.Asked("power") != 3 {
			t.Fatalf("%+v, %d servers, %d power", v, c.cloud.Asked("create server"), c.cloud.Asked("power"))
		}
	})
	try("machines of every kind", func(t *testing.T, c *oracleCase) {
		for _, one := range []struct {
			machine, image, zone string
			cores, memory        float64
		}{{"VM.Standard.A1.Flex-2-12", "aarch64", "eu-frankfurt-1-ad-1", 2, 12}, {"VM.Standard.E5.Flex-4-8", "canonical-ubuntu-22.04-2026", "eu-frankfurt-1-ad-2", 2, 8}} {
			var s contract.Server
			c.must("servers.create", lone(one.machine, func(p *contract.CreateServerParams) {
				p.Machine, p.Image.Version, p.DiskGb, p.PublicAddress, p.Bootstrap = one.machine, "22.04", 80, contract.NoAddress, nil
			}), &s)
			sent := c.cloud.Body("create server")
			config, source := sent["shapeConfig"].(map[string]any), sent["sourceDetails"].(map[string]any)
			if s.Machine != one.machine || s.Zone != one.zone || (s.Architecture == contract.ARM) != strings.Contains(one.machine, "A1") || s.Addresses.Public4 != "" || config["ocpus"] != one.cores ||
				config["memoryInGBs"] != one.memory || !strings.Contains(source["imageId"].(string), one.image) || source["bootVolumeSizeInGBs"] != 80.0 {
				t.Fatalf("%+v %v", s, sent)
			}
			if script := unpacked(t, sent["metadata"].(map[string]any)["user_data"]); !strings.HasPrefix(script, "#!/bin/sh\nif [ -f") {
				t.Fatalf("the system's own firewall stays closed: %s", script)
			}
		}
	})
	try("power", func(t *testing.T, c *oracleCase) {
		var before, now contract.Server
		c.must("servers.create", lone("node", nil), &before)
		for _, step := range []struct {
			to   string
			want contract.ServerStatus
		}{{"off", contract.ServerStopped}, {"off", contract.ServerStopped}, {"on", contract.ServerRunning}, {"on", contract.ServerRunning}, {"reboot", contract.ServerRunning}} {
			if c.must("servers.power", contract.PowerParams{Ref: before.Ref, To: step.to}, &now); now.Status != step.want || now.Addresses.Public4 != before.Addresses.Public4 {
				t.Fatalf("%s: %+v", step.to, now)
			}
		}
		if c.cloud.Asked("power") != 3 {
			t.Fatalf("%v", c.cloud.Calls)
		}
		c.refused(protocol.InvalidRequest, "turned on, off or rebooted", "servers.power", contract.PowerParams{Ref: before.Ref, To: "sideways"})
		c.must("servers.power", contract.PowerParams{Ref: before.Ref, To: "off"}, nil)
		c.refused(protocol.Conflict, "is not running", "servers.power", contract.PowerParams{Ref: before.Ref, To: "reboot"})
	})
	try("volumes", func(t *testing.T, c *oracleCase) {
		var s contract.Server
		c.must("servers.create", oracleServer, &s)
		at := ref(contract.Ref{ID: "eu-frankfurt-1/" + s.Volumes[0].ID})
		var v contract.Volume
		c.told("volumes.get", at, &v)
		if v.Server != s.ID || v.Device != s.Volumes[0].Device || v.SizeGb != 60 || v.Name != "node-1-shared" || v.Location != "eu-frankfurt-1" {
			t.Fatalf("%+v", v)
		}
		if c.must("volumes.expand", contract.ExpandVolumeParams{Ref: at.Ref, SizeGb: 70}, &v); v.SizeGb != 70 || v.Server != s.ID {
			t.Fatalf("%+v", v)
		}
		var l contract.VolumesResult
		if c.told("volumes.list", contract.ListParams{Labels: contract.Labels{contract.LabelRole: "data"}}, &l); len(l.Volumes) != 1 || l.Volumes[0].SizeGb != 50 {
			t.Fatalf("%+v", l)
		}
		for range 2 {
			c.must("volumes.detach", at, &v)
		}
		for range 2 {
			c.must("volumes.delete", at, nil)
		}
		c.expect(t, 3)
	})
	try("a server Oracle took away later", func(t *testing.T, c *oracleCase) {
		f := quickOracle
		f.Full = []string{"1", "2"}
		c.cloud.SetFaults(f)
		var before, now contract.Server
		o := c.finish(t, c.p, NewRecord("servers.create", home, "lost", oracleServer))
		_ = json.Unmarshal(o.Value, &before)
		c.cloud.Lose(before.ID)
		c.cloud.SetFaults(quickOracle)
		o = c.finish(t, c.p, NewRecord("servers.create", home, "lost", oracleServer))
		if _ = json.Unmarshal(o.Value, &now); o.State != contract.Done || now.ID == before.ID || now.Addresses.Public4 != before.Addresses.Public4 || len(now.Volumes) != 2 || now.Volumes[0].ID != before.Volumes[0].ID {
			t.Fatalf("%v %+v", o.Error, now)
		}
		c.expect(t, 4)
	})
	try("a network that lets others in", func(t *testing.T, c *oracleCase) {
		c.cloud.Edit("securitylist", func(_ string, f map[string]any) {
			f["ingressSecurityRules"] = []any{map[string]any{"protocol": "6", "source": "0.0.0.0/0"}}
		})
		c.refused(protocol.InvalidRequest, "lets others in", "servers.create", lone("one", nil))
	})
	try("the same server again after it was deleted", func(t *testing.T, c *oracleCase) {
		last := ""
		for range 3 {
			o := c.finish(t, c.p, NewRecord("servers.create", home, "same", oracleServer))
			if o.State != contract.Done || o.Resources[0].ID == last {
				t.Fatalf("%v %+v", o.Error, o.Resources)
			}
			last = o.Resources[0].ID
			c.clean(t, c.p, o.Resources)
		}
	})
}

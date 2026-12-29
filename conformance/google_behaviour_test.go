package conformance

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakegoogle"
	"github.com/flui-cloud/infra/protocol"
)

type googleCase = bench[*fakegoogle.Cloud]

var quickGoogle = fakegoogle.Faults{Ready: 20 * time.Millisecond}

func onGoogle(t *testing.T) func(name string, f func(t *testing.T, c *googleCase)) {
	path := build(t, "flui-provider-google", hastyGoogle)
	return func(name string, f func(t *testing.T, c *googleCase)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cloud, conn := googleAccount(t)
			s := Subject{Path: path, connection: conn, world: googleWorld{cloud}}
			cloud.SetFaults(quickGoogle)
			f(t, &googleCase{Subject: s, t: t, cloud: cloud, p: s.start(t)})
		})
	}
}

// simple is a server with nothing beside it.
func simple(name string, change func(p *contract.CreateServerParams)) contract.CreateServerParams {
	p := googleServer
	p.Name, p.Volumes, p.PublicAddress = name, nil, ""
	if change != nil {
		change(&p)
	}
	return p
}

func in(n contract.Network) []contract.ServerNetwork {
	return []contract.ServerNetwork{{Ref: n.Ref}}
}

func TestGoogleServers(t *testing.T) {
	t.Parallel()
	try := onGoogle(t)
	try("a whole server", func(t *testing.T, c *googleCase) {
		var n contract.Network
		c.must("networks.create", googleNetwork, &n)
		if n.Location != "europe-west4" || n.Range != "10.0.0.0/16" || n.Name != "Net 1" || len(n.Subnets) != 2 || n.Subnets[0].Location != "europe-west4-a" || n.Subnets[1].Location != "europe-west4-a" ||
			n.Subnets[0].Gateway != "10.0.1.1" || n.Labels["flui-cluster-id"] != "c 1/é]" || len(n.Labels) != 5 || n.CreatedAt == nil {
			t.Fatalf("%+v", n)
		}
		var f contract.Firewall
		wall := googleFirewall
		wall.Network = &n.Ref
		c.must("firewalls.create", wall, &f)
		var s contract.Server
		p := googleServer
		p.Networks, p.Firewalls = in(n), []contract.Ref{f.Ref}
		made := c.must("servers.create", p, &s)
		if s.Name != "Node 1" || s.Zone != "europe-west4-a" || s.Location != "europe-west4" || s.Status != contract.ServerRunning || s.Addresses.Public4 == "" || !s.Addresses.Public4Survives ||
			s.Addresses.Private[0].Network != n.ID || s.InitialUser != "ubuntu" || s.Labels["Loud"] != "YES" || s.Labels[contract.LabelInstallation] != home {
			t.Fatalf("%+v", s)
		}
		if v := s.Volumes[0]; v.Device != "/dev/disk/by-id/google-node-1-shared" || v.Role != "shared" || v.SizeGb != 20 {
			t.Fatalf("%+v", v)
		}
		sent := c.cloud.Body("create server")
		said := map[string]any{}
		for _, one := range sent["metadata"].(map[string]any)["items"].([]any) {
			item := one.(map[string]any)
			said[item["key"].(string)] = item["value"]
		}
		labels := sent["labels"].(map[string]any)
		if said["user-data"] != googleServer.Bootstrap.Script || said["ssh-keys"] != "ubuntu:ssh-ed25519 AAAAC3Nza flui" || said["enable-oslogin"] != "FALSE" || said["block-project-ssh-keys"] != "TRUE" ||
			labels["managed-by"] != "flui-cloud" || labels["Loud"] != nil || sent["serviceAccounts"] != nil {
			t.Fatalf("%v", sent)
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
		c.must("servers.delete", ref(s.Ref), nil)
		c.expect(t, 6)
		c.must("volumes.delete", ref(s.Volumes[0].Ref), nil)
		c.must("firewalls.delete", ref(f.Ref), nil)
		c.must("networks.delete", ref(n.Ref), nil)
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: made.Resources}, nil)
		c.expect(t, 0)
	})
	try("what cannot be made is refused before anything is", func(t *testing.T, c *googleCase) {
		c.cloud.Add("instances", "theirs", "zones/europe-west4-a", fakegoogle.M{})
		var n, far contract.Network
		c.must("networks.create", googleNetwork, &n)
		c.must("networks.create", contract.CreateNetworkParams{Name: "far", Range: "10.1.0.0/16", Location: "europe-west8"}, &far)
		apart := googleNetwork
		apart.Name, apart.Subnets = "apart", []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "europe-west4-a"}, {Range: "10.0.2.0/24", Location: "europe-west4-b"}}
		var two contract.Network
		c.must("networks.create", apart, &two)
		var f contract.Firewall
		c.must("firewalls.create", googleFirewall, &f)
		for says, change := range map[string]func(p *contract.CreateServerParams){
			"is not offered in europe-west4.":               func(p *contract.CreateServerParams) { p.Machine = "x9-huge" },
			"where the network is. It is in europe-west4-b": func(p *contract.CreateServerParams) { p.Machine = "n4-standard-2" },
			"The network is in europe-west4-a, not in":      func(p *contract.CreateServerParams) { p.Zone = "europe-west4-b" },
			"covers more than one zone":                     func(p *contract.CreateServerParams) { p.Networks = in(two) },
			"has no zone europe-west4-x":                    func(p *contract.CreateServerParams) { p.Zone = "europe-west4-x" },
			"has no subnet in europe-west4":                 func(p *contract.CreateServerParams) { p.Networks = in(far) },
			"is not in europe-west4.":                       func(p *contract.CreateServerParams) { p.Zone = "europe-west8-a" },
			"ubuntu 18.04 is not offered":                   func(p *contract.CreateServerParams) { p.Image.Version = "18.04" },
			"The disk needs at least 10 GB":                 func(p *contract.CreateServerParams) { p.DiskGb = 4 },
			"is in one network":                             func(p *contract.CreateServerParams) { p.Networks = nil },
			"has to start with #!":                          func(p *contract.CreateServerParams) { p.Bootstrap = &contract.Bootstrap{Script: "echo"} },
			"too long for Google Cloud":                     func(p *contract.CreateServerParams) { p.Bootstrap = &contract.Bootstrap{Script: "#!" + noise(300000)} },
			"has no public address, or a fixed one":         func(p *contract.CreateServerParams) { p.PublicAddress = "always" },
			"has at least 10 GB": func(p *contract.CreateServerParams) {
				p.Volumes = []contract.VolumeToCreate{{Role: "a", Name: "a", SizeGb: 5}}
			},
			"is in another network than the server": func(p *contract.CreateServerParams) { p.Networks, p.Firewalls = in(n), []contract.Ref{f.Ref} },
			"One of the firewalls is not at Google": func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{{ID: "12"}} },
			"There is no network 12": func(p *contract.CreateServerParams) {
				p.Networks[0] = contract.ServerNetwork{Ref: contract.Ref{ID: "12"}}
			},
			"\"mars-1\" is not a region": func(p *contract.CreateServerParams) { p.Location = "mars-1" },
			"too long by":                func(p *contract.CreateServerParams) { p.Labels = contract.Labels{"x": strings.Repeat("x", 3000)} },
		} {
			c.refused(protocol.InvalidRequest, says, "servers.create", simple("node", func(p *contract.CreateServerParams) {
				p.Networks = in(n)
				change(p)
			}))
		}
		c.refused(protocol.Conflict, "\"theirs\" is already there", "servers.create", simple("Theirs", nil))
		if c.cloud.Asked("create server")+c.cloud.Asked("create address")+c.cloud.Asked("create disk") != 0 {
			t.Fatal("something was made")
		}
	})
	try("a server in the zone it asks for", func(t *testing.T, c *googleCase) {
		apart := googleNetwork
		apart.Subnets = []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "europe-west4-a"}, {Range: "10.0.2.0/24", Location: "europe-west4-b"}}
		var n contract.Network
		c.must("networks.create", apart, &n)
		for _, one := range []struct{ machine, version, image, disk string }{{"n4-standard-2", "24.04", "ubuntu-2404-lts-amd64-v", "hyperdisk-balanced"},
			{"c4a-standard-1", "22.04", "ubuntu-2204-lts-arm64-v", "hyperdisk-balanced"}, {"e2-medium", "22.04", "ubuntu-2204-lts-v", "pd-balanced"}} {
			var s contract.Server
			c.must("servers.create", simple(one.machine, func(p *contract.CreateServerParams) {
				p.Machine, p.Zone, p.Image.Version, p.Networks = one.machine, "europe-west4-b", one.version, in(n)
				p.Volumes = []contract.VolumeToCreate{{Role: "data", Name: one.machine + "-data", SizeGb: 10}}
			}), &s)
			boot := c.cloud.Body("create server")["disks"].([]any)[0].(map[string]any)["initializeParams"].(map[string]any)
			if s.Zone != "europe-west4-b" || (s.Architecture == contract.ARM) != strings.HasPrefix(one.machine, "c4a") || !strings.Contains(boot["sourceImage"].(string), one.image) ||
				!strings.HasSuffix(boot["diskType"].(string), "/"+one.disk) || boot["diskSizeGb"] != "40" || len(s.Volumes) != 1 {
				t.Fatalf("%+v %v", s, boot)
			}
		}
	})
	try("no room and no more quota are said late", func(t *testing.T, c *googleCase) {
		f := quickGoogle
		f.Late = map[string][]fakegoogle.Failure{"create server": {{Status: 503, Reason: "ZONE_RESOURCE_POOL_EXHAUSTED", Message: "The zone 'projects/" + fakegoogle.Project + "/zones/europe-west4-a' does not have enough resources"},
			{Status: 403, Reason: "QUOTA_EXCEEDED", Message: "Quota 'CPUS_ALL_REGIONS' exceeded.  Limit: 12.0 globally."}}}
		f.Refused = map[string][]fakegoogle.Failure{"create disk": {{Status: 403, Reason: "quotaExceeded", Message: "Quota 'SSD_TOTAL_GB' exceeded."}}}
		c.cloud.SetFaults(f)
		c.refused(protocol.Quota, "SSD_TOTAL_GB", "servers.create", simple("full", func(p *contract.CreateServerParams) { p.Volumes = googleServer.Volumes }))
		c.refused(protocol.Capacity, "no room", "servers.create", simple("one", nil))
		p := googleServer
		o := c.finish(t, c.p, NewRecord("servers.create", home, "quota", p))
		if o.State != contract.Failed || o.Error.Code != protocol.Quota || !strings.Contains(o.Error.Limit, "CPUS_ALL_REGIONS") || strings.Contains(o.Error.Provider.Message, fakegoogle.Project) {
			t.Fatalf("%+v", o.Error)
		}
		c.clean(t, c.p, o.Resources)
	})
	try("what the service account may not do", func(t *testing.T, c *googleCase) {
		f := quickGoogle
		f.Refused = map[string][]fakegoogle.Failure{"create network": {{Status: 403, Reason: "forbidden",
			Message: "Required 'compute.networks.create' permission for 'projects/" + fakegoogle.Project + "/global/networks/net-1'"}}}
		c.cloud.SetFaults(f)
		c.refused(protocol.PermissionDenied, "It needs the permission compute.networks.create.", "networks.create", googleNetwork)
	})
	try("something else going on is waited for", func(t *testing.T, c *googleCase) {
		f := quickGoogle
		busy := fakegoogle.Failure{Status: 400, Reason: "resourceNotReady", Message: "The resource is not ready"}
		used := fakegoogle.Failure{Status: 400, Reason: "RESOURCE_IN_USE_BY_ANOTHER_RESOURCE", Message: "It is already being used"}
		f.Refused = map[string][]fakegoogle.Failure{"create subnet": {busy, busy}, "create server": {busy}, "delete disk": {busy}}
		f.Late = map[string][]fakegoogle.Failure{"delete network": {used}, "delete disk": {used}}
		c.cloud.SetFaults(f)
		net := c.must("networks.create", googleNetwork, nil)
		made := c.must("servers.create", googleServer, nil)
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: made.Resources}, nil)
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: net.Resources}, nil)
		c.expect(t, 0)
	})
	try("power", func(t *testing.T, c *googleCase) {
		for _, fixed := range []bool{true, false} {
			var before, now contract.Server
			c.must("servers.create", simple("node", func(p *contract.CreateServerParams) {
				if fixed {
					p.PublicAddress = contract.FixedAddress
				}
			}), &before)
			for _, step := range []struct {
				to   string
				want contract.ServerStatus
			}{{"off", contract.ServerStopped}, {"off", contract.ServerStopped}, {"on", contract.ServerRunning}, {"reboot", contract.ServerRunning}} {
				if c.must("servers.power", contract.PowerParams{Ref: before.Ref, To: step.to}, &now); now.Status != step.want {
					t.Fatalf("%s: %s", step.to, now.Status)
				}
			}
			if before.Addresses.Public4Survives != fixed || (now.Addresses.Public4 == before.Addresses.Public4) != fixed || now.Addresses.Public4 == "" {
				t.Fatalf("%v: %+v %+v", fixed, before.Addresses, now.Addresses)
			}
			for range 2 {
				c.must("servers.delete", ref(before.Ref), nil)
			}
			c.expect(t, 0)
		}
		c.refused(protocol.InvalidRequest, "turned on, off or rebooted", "servers.power", contract.PowerParams{Ref: standingServer(c), To: "sideways"})
	})
	try("volumes", func(t *testing.T, c *googleCase) {
		var s contract.Server
		c.must("servers.create", googleServer, &s)
		at := ref(contract.Ref{ID: "europe-west4/" + s.Volumes[0].ID})
		var v contract.Volume
		c.told("volumes.get", at, &v)
		if v.Server != s.ID || v.Device != s.Volumes[0].Device || v.SizeGb != 20 || v.Name != "node-1-shared" || v.Location != "europe-west4" {
			t.Fatalf("%+v", v)
		}
		c.must("volumes.expand", contract.ExpandVolumeParams{Ref: at.Ref, SizeGb: 30}, &v)
		if v.SizeGb != 30 || v.Server != s.ID {
			t.Fatalf("%+v", v)
		}
		var l contract.VolumesResult
		if c.told("volumes.list", contract.ListParams{}, &l); len(l.Volumes) != 2 {
			t.Fatalf("the first disk of a server is not a volume: %+v", l)
		}
		c.must("volumes.detach", at, &v)
		for range 2 {
			c.must("volumes.delete", at, nil)
		}
		c.expect(t, 3)
	})
	try("the same server again after it was deleted", func(t *testing.T, c *googleCase) {
		last := ""
		for range 3 {
			o := c.finish(t, c.p, NewRecord("servers.create", home, "same", googleServer))
			if o.State != contract.Done || o.Resources[0].ID == last {
				t.Fatalf("%v %+v", o.Error, o.Resources)
			}
			last = o.Resources[0].ID
			c.clean(t, c.p, o.Resources)
		}
	})
	try("work that fails late is asked again, or says why", func(t *testing.T, c *googleCase) {
		busy := fakegoogle.Failure{Status: 503, Reason: "INTERNAL_ERROR", Message: "Internal error."}
		unready := fakegoogle.Failure{Status: 400, Reason: "RESOURCE_NOT_READY", Message: "The resource is not ready"}
		f := quickGoogle
		f.Late = map[string][]fakegoogle.Failure{"create server": {busy, unready}, "create disk": {busy}, "create address": {unready}, "label address": {busy}}
		c.cloud.SetFaults(f)
		var s contract.Server
		o := c.must("servers.create", simple("node", func(p *contract.CreateServerParams) {
			p.PublicAddress, p.Volumes = contract.FixedAddress, googleServer.Volumes
		}), &s)
		if len(o.Resources) != 2+len(googleServer.Volumes) || s.Status != contract.ServerRunning {
			t.Fatalf("%+v %+v", s, o.Resources)
		}
		f.Late = map[string][]fakegoogle.Failure{"stop server": {busy}, "reset server": {busy}, "delete server": {{Status: 400, Reason: "RESOURCE_IN_USE_BY_ANOTHER_RESOURCE", Message: "In use"}}}
		c.cloud.SetFaults(f)
		c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: "reboot"}, nil)
		c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: "off"}, nil)
		if c.cloud.Asked("reset server") != 2 || c.cloud.Asked("stop server") != 2 {
			t.Fatalf("%v", c.cloud.Calls)
		}
		c.must("servers.delete", ref(s.Ref), nil)
		f.Late = map[string][]fakegoogle.Failure{"create server": {{Status: 400, Reason: "RESOURCE_IN_USE_BY_ANOTHER_RESOURCE", Message: "The disk is already being used"}}}
		c.cloud.SetFaults(f)
		c.refused(protocol.Conflict, "already being used", "servers.create", simple("other", nil))
	})
	try("the name of the first disk", func(t *testing.T, c *googleCase) {
		c.cloud.Add("disks", "taken", "zones/europe-west4-a", fakegoogle.M{"sizeGb": "40"})
		c.refused(protocol.Conflict, "the first disk of the server needs that name", "servers.create", simple("taken", nil))
		c.refused(protocol.InvalidRequest, "the name of its server", "servers.create", simple("same", func(p *contract.CreateServerParams) {
			p.Volumes = []contract.VolumeToCreate{{Name: "same", Role: "data", SizeGb: 10}}
		}))
	})
	try("a server that is off is not rebooted", func(t *testing.T, c *googleCase) {
		s := standingServer(c)
		c.must("servers.power", contract.PowerParams{Ref: s, To: "off"}, nil)
		c.refused(protocol.Conflict, "is not running", "servers.power", contract.PowerParams{Ref: s, To: "reboot"})
	})
	try("the console", func(t *testing.T, c *googleCase) {
		var out contract.ConsoleOutput
		if c.told("console.output", contract.ConsoleParams{Ref: standingServer(c), Lines: 2}, &out); out.Text != "two\nthree" {
			t.Fatalf("%q", out.Text)
		}
	})
}

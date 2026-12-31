package conformance

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeazure"
	"github.com/flui-cloud/infra/protocol"
)

type azureCase = bench[*fakeazure.Cloud]

var quickAzure = fakeazure.Faults{Ready: 20 * time.Millisecond}

func onAzure(t *testing.T) func(name string, f func(t *testing.T, c *azureCase)) {
	path := build(t, "flui-provider-azure", hastyAzure)
	return func(name string, f func(t *testing.T, c *azureCase)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cloud := fakeazure.New()
			if strings.HasPrefix(name, "an account nobody used") {
				cloud = fakeazure.Empty()
			}
			s := Subject{Path: path, connection: azureAccount(t, cloud), world: azureWorld{cloud}}
			cloud.SetFaults(quickAzure)
			f(t, &azureCase{Subject: s, t: t, cloud: cloud, p: s.start(t)})
		})
	}
}

// unadorned is a server with nothing beside it, in a zone nobody chose.
func unadorned(name string, change func(p *contract.CreateServerParams)) contract.CreateServerParams {
	p := azureServer
	p.Name, p.Volumes, p.PublicAddress, p.Zone = name, nil, "", ""
	if change != nil {
		change(&p)
	}
	return p
}

func (c *bench[C]) advance(method string, params any) error {
	c.n++
	_, err := NewRecord(method, home, "early", params).Advance(c.p, c.connection, 20*time.Second)
	return err
}

func TestAzureServers(t *testing.T) {
	t.Parallel()
	try := onAzure(t)
	try("a whole server", func(t *testing.T, c *azureCase) {
		var n contract.Network
		c.must("networks.create", azureNetwork, &n)
		if n.Location != "italynorth" || n.Range != "10.0.0.0/16" || n.Name != "Net 1" || len(n.Subnets) != 2 || n.Subnets[0].Location != "italynorth" ||
			n.Subnets[0].Gateway != "10.0.1.1" || n.Labels["flui-cluster-id"] != "c 1/é&=]" || len(n.Labels) != 5 {
			t.Fatalf("%+v", n)
		}
		var f contract.Firewall
		wall := azureFirewall
		wall.Network = &n.Ref
		c.must("firewalls.create", wall, &f)
		var s contract.Server
		p := azureServer
		p.Networks, p.Firewalls = in(n), []contract.Ref{f.Ref}
		made := c.must("servers.create", p, &s)
		if s.Name != "Node 1" || s.Zone != "italynorth-1" || s.Location != "italynorth" || s.Machine != "Standard_B2s" || s.Status != contract.ServerRunning ||
			s.Addresses.Public4 == "" || !s.Addresses.Public4Survives || s.Addresses.Private[0].Network != n.ID || s.InitialUser != "ubuntu" || s.Labels["Loud"] != "YES" || s.Labels[contract.LabelInstallation] != home {
			t.Fatalf("%+v", s)
		}
		if a, b := s.Volumes[0], s.Volumes[1]; a.Device != "/dev/disk/azure/scsi1/lun0" || a.Role != "shared" || a.SizeGb != 20 || b.Device != "/dev/disk/azure/scsi1/lun1" {
			t.Fatalf("%+v", s.Volumes)
		}
		sent := c.cloud.Body("put virtualMachines")["properties"].(fakeazure.M)
		script, _ := base64.StdEncoding.DecodeString(sent["osProfile"].(fakeazure.M)["customData"].(string))
		if string(script) != "#!/bin/bash\necho hello\n" || c.cloud.Asked("put virtualMachines") != 1 || c.cloud.Asked("put disks") != 2 {
			t.Fatalf("%s %v", script, c.cloud.Calls)
		}
		var read contract.Firewall
		if c.told("firewalls.get", ref(f.Ref), &read); !slices.Equal(read.Servers, []string{s.ID}) {
			t.Fatalf("%+v", read)
		}
		if err := c.advance("networks.delete", ref(n.Ref)); !protocol.Is(err, protocol.Conflict) {
			t.Fatalf("a server would have lost its network: %v", err)
		}
		c.refused(protocol.Conflict, "still protects a server", "firewalls.delete", ref(f.Ref))
		c.refused(protocol.Conflict, "still in use", "volumes.delete", ref(s.Volumes[0].Ref))
		for range 2 {
			c.must("servers.delete", ref(s.Ref), nil)
		}
		c.expect(t, 4)
		c.must("volumes.delete", ref(s.Volumes[0].Ref), nil)
		c.must("firewalls.delete", ref(f.Ref), nil)
		for range 2 {
			c.must("networks.delete", ref(n.Ref), nil)
		}
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: made.Resources}, nil)
		c.expect(t, 0)
	})
	try("an account nobody used yet", func(t *testing.T, c *azureCase) {
		var l contract.ServersResult
		if c.told("servers.list", contract.ListParams{}, &l); len(l.Servers) != 0 {
			t.Fatalf("%+v", l)
		}
		var n contract.Network
		c.must("networks.create", azureNetwork, &n)
		c.must("servers.create", unadorned("one", func(p *contract.CreateServerParams) { p.Networks = in(n) }), nil)
		if c.cloud.Asked("put group") != 1 || c.cloud.Asked("post service") != 2 {
			t.Fatalf("%v", c.cloud.Calls)
		}
	})
	try("an account nobody used, and an application that may not prepare it", func(t *testing.T, c *azureCase) {
		f := quickAzure
		f.Forbidden = []string{"put group"}
		c.cloud.SetFaults(f)
		c.refused(protocol.PermissionDenied, "may not make the resource group flui", "networks.create", azureNetwork)
		f.Forbidden = []string{"post service"}
		c.cloud.SetFaults(f)
		c.refused(protocol.PermissionDenied, "Microsoft.Compute is off", "networks.create", azureNetwork)
	})
	try("what cannot be made is refused before anything is", func(t *testing.T, c *azureCase) {
		var n, far contract.Network
		c.must("networks.create", azureNetwork, &n)
		c.must("networks.create", contract.CreateNetworkParams{Name: "far", Range: "10.1.0.0/16", Location: "westeurope"}, &far)
		var f contract.Firewall
		c.must("firewalls.create", contract.CreateFirewallParams{Name: "far", Location: "westeurope", Rules: []contract.Rule{ssh}}, &f)
		for says, change := range map[string]func(p *contract.CreateServerParams){
			"is not a machine this module": func(p *contract.CreateServerParams) { p.Machine = "Standard_NC4as_T4_v3" },
			"offers in italynorth":         func(p *contract.CreateServerParams) { p.Machine = "Standard_D2s_v7" },
			"is not offered in zone 3. It is in 1, 2.": func(p *contract.CreateServerParams) {
				p.Machine, p.Zone = "Standard_D2as_v5", "italynorth-3"
			},
			"has no zone italynorth-7":     func(p *contract.CreateServerParams) { p.Zone = "italynorth-7" },
			"is not in italynorth.":        func(p *contract.CreateServerParams) { p.Zone = "westeurope-1" },
			"The network is in westeurope": func(p *contract.CreateServerParams) { p.Networks = in(far) },
			"has no such subnet":           func(p *contract.CreateServerParams) { p.Networks[0].Subnet = "10.7.0.0/24" },
			"ubuntu 18.04 is not offered":  func(p *contract.CreateServerParams) { p.Image.Version = "18.04" },
			"The first disk in Azure has":  func(p *contract.CreateServerParams) { p.DiskGb = 20 },
			"is in one network":            func(p *contract.CreateServerParams) { p.Networks = nil },
			"Give at least one key":        func(p *contract.CreateServerParams) { p.SSHKeys = nil },
			"has no public address, or a":  func(p *contract.CreateServerParams) { p.PublicAddress = "always" },
			"behind one firewall only":     func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{f.Ref, f.Ref} },
			"The firewall far is in west":  func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{f.Ref} },
			"The firewall is not in Azure": func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{{ID: "12"}} },
			"is not a region this":         func(p *contract.CreateServerParams) { p.Location = "eastus" },
			"too long for this provider":   func(p *contract.CreateServerParams) { p.Labels = contract.Labels{"x": strings.Repeat("x", 3000)} },
			"too long for Azure by 1 bytes": func(p *contract.CreateServerParams) {
				p.Bootstrap = &contract.Bootstrap{Script: strings.Repeat("x", 65536)}
			},
			"can have at most 4 volumes": func(p *contract.CreateServerParams) { p.Volumes = disksOf("a", "b", "c", "d", "e") },
			"Two volumes are called":     func(p *contract.CreateServerParams) { p.Volumes = disksOf("a", "a") },
			"There is no such network in Az": func(p *contract.CreateServerParams) {
				p.Networks = []contract.ServerNetwork{{Ref: contract.Ref{ID: "12"}}}
			},
		} {
			c.refused(protocol.InvalidRequest, says, "servers.create", unadorned("node", func(p *contract.CreateServerParams) {
				p.Networks = in(n)
				change(p)
			}))
		}
		c.refused(protocol.Capacity, "does not give this machine", "servers.create", unadorned("node", func(p *contract.CreateServerParams) { p.Machine = "Standard_E2as_v5" }))
		tight := quickAzure
		tight.May = map[string]int{"cores": 1}
		c.cloud.SetFaults(tight)
		c.refused(protocol.Quota, "of every kind together", "servers.create", unadorned("node", nil))
		if c.cloud.Asked("put virtualMachines")+c.cloud.Asked("put publicIPAddresses")+c.cloud.Asked("put disks") != 0 {
			t.Fatal("something was made")
		}
	})
	try("a server Azure cannot start", func(t *testing.T, c *azureCase) {
		for _, one := range []struct {
			at    string
			fault fakeazure.Failure
			code  protocol.Code
			says  string
		}{
			{"now", fakeazure.Failure{Status: 409, Code: "SkuNotAvailable", Message: "x"}, protocol.Capacity, "no room"},
			{"now", fakeazure.Failure{Status: 409, Code: "OperationNotAllowed", Message: "Operation could not be completed as it results in exceeding approved Total Regional Cores quota."}, protocol.Quota, "Total Regional Cores"},
			{"now", fakeazure.Failure{Status: 403, Code: "RequestDisallowedByPolicy", Message: "Resource was disallowed by policy."}, protocol.PermissionDenied, "A policy"},
			{"later", fakeazure.Failure{Code: "ZonalAllocationFailed", Message: "Allocation failed."}, protocol.Capacity, "no room"},
			{"later", fakeazure.Failure{Code: "OSProvisioningClientError", Message: "OS provisioning failed for VM '/subscriptions/33333333-aaaa-4bbb-8ccc-000000000003/x/y'."}, protocol.InvalidRequest, "OS provisioning failed for VM 'y'"},
		} {
			f := quickAzure
			if one.at == "later" {
				f.Late = []fakeazure.Failure{one.fault}
			} else {
				f.Refused = map[string][]fakeazure.Failure{"put virtualMachines": {one.fault}}
			}
			c.cloud.SetFaults(f)
			o := c.finish(t, c.p, NewRecord("servers.create", home, one.fault.Code+one.at, azureServer))
			if o.State != contract.Failed || o.Error.Code != one.code || !strings.Contains(o.Error.Message, one.says) || strings.Contains(o.Error.Error(), "33333333") {
				t.Fatalf("%s: %+v", one.fault.Code, o.Error)
			}
			c.clean(t, c.p, o.Resources)
		}
	})
	try("machines of every kind", func(t *testing.T, c *azureCase) {
		for _, one := range []struct{ machine, image, version string }{{"Standard_B2pls_v2", "server-arm64", "24.04"}, {"Standard_D2as_v5", "22_04-lts-gen2", "22.04"}, {"Standard_B2pls_v2", "22_04-lts-arm64", "22.04"}} {
			var s contract.Server
			c.must("servers.create", unadorned(one.image, func(p *contract.CreateServerParams) {
				p.Machine, p.Image.Version, p.DiskGb, p.PublicAddress, p.Bootstrap = one.machine, one.version, 80, contract.NoAddress, nil
			}), &s)
			store := c.cloud.Body("put virtualMachines")["properties"].(fakeazure.M)["storageProfile"].(fakeazure.M)
			if s.Machine != one.machine || s.Zone != "" || (s.Architecture == contract.ARM) != strings.Contains(one.machine, "p") || s.Addresses.Public4 != "" || len(s.Addresses.Private) != 1 ||
				store["imageReference"].(fakeazure.M)["sku"] != one.image || store["osDisk"].(fakeazure.M)["diskSizeGB"] != 80.0 {
				t.Fatalf("%+v %v", s, store)
			}
		}
	})
	try("power", func(t *testing.T, c *azureCase) {
		var before, now contract.Server
		c.must("servers.create", unadorned("node", nil), &before)
		for _, step := range []struct {
			to   string
			want contract.ServerStatus
		}{{"off", contract.ServerStopped}, {"off", contract.ServerStopped}, {"on", contract.ServerRunning}, {"on", contract.ServerRunning}, {"reboot", contract.ServerRunning}} {
			if c.must("servers.power", contract.PowerParams{Ref: before.Ref, To: step.to}, &now); now.Status != step.want || now.Addresses.Public4 != before.Addresses.Public4 {
				t.Fatalf("%s: %+v", step.to, now)
			}
		}
		if c.cloud.Asked("post deallocate") != 1 || c.cloud.Asked("post start") != 1 || c.cloud.Asked("post restart") != 1 {
			t.Fatalf("%v", c.cloud.Calls)
		}
		c.refused(protocol.InvalidRequest, "turned on, off or rebooted", "servers.power", contract.PowerParams{Ref: before.Ref, To: "sideways"})
		c.must("servers.power", contract.PowerParams{Ref: before.Ref, To: "off"}, nil)
		c.refused(protocol.Conflict, "is not running", "servers.power", contract.PowerParams{Ref: before.Ref, To: "reboot"})
		f := quickAzure
		f.Late = []fakeazure.Failure{{Code: "AllocationFailed", Message: "Allocation failed."}}
		c.cloud.SetFaults(f)
		c.refused(protocol.Capacity, "no room", "servers.power", contract.PowerParams{Ref: before.Ref, To: "on"})
		c.must("servers.power", contract.PowerParams{Ref: before.Ref, To: "on"}, nil)
		c.must("servers.delete", ref(before.Ref), nil)
		c.expect(t, 0)
	})
	try("a server that just came up is not asked to stop yet", func(t *testing.T, c *azureCase) {
		f := quickAzure
		f.Boots = 100 * time.Millisecond
		c.cloud.SetFaults(f)
		var s contract.Server
		c.must("servers.create", unadorned("one", nil), &s)
		for _, to := range []string{"reboot", "off", "on", "reboot", "reboot", "off", "on"} {
			c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: to}, nil)
		}
		c.must("servers.delete", ref(s.Ref), nil)
		made := c.must("servers.create", unadorned("two", nil), nil)
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: made.Resources}, nil)
		if c.cloud.Missed != 0 {
			t.Fatalf("%d requests were missed: %v", c.cloud.Missed, c.cloud.Calls)
		}
		c.expect(t, 0)
	})
	try("a reboot whose answer is lost is not asked twice", func(t *testing.T, c *azureCase) {
		var s contract.Server
		c.must("servers.create", unadorned("one", nil), &s)
		c.cloud.SetFaults(fakeazure.Faults{Ready: 400 * time.Millisecond, FailAtWrite: 1})
		c.must("servers.power", contract.PowerParams{Ref: s.Ref, To: "reboot"}, nil)
		if c.cloud.Asked("post restart") != 1 {
			t.Fatalf("%v", c.cloud.Calls)
		}
	})
	try("volumes", func(t *testing.T, c *azureCase) {
		var s contract.Server
		c.must("servers.create", azureServer, &s)
		at := ref(contract.Ref{ID: "italynorth/" + s.Volumes[0].ID})
		var v contract.Volume
		c.told("volumes.get", at, &v)
		if v.Server != s.ID || v.Device != s.Volumes[0].Device || v.SizeGb != 20 || v.Name != "node-1-shared" || v.Location != "italynorth" {
			t.Fatalf("%+v", v)
		}
		if c.must("volumes.expand", contract.ExpandVolumeParams{Ref: at.Ref, SizeGb: 70}, &v); v.SizeGb != 70 || v.Server != s.ID {
			t.Fatalf("%+v", v)
		}
		var l contract.VolumesResult
		if c.told("volumes.list", contract.ListParams{Labels: contract.Labels{contract.LabelRole: "data"}}, &l); len(l.Volumes) != 1 || l.Volumes[0].SizeGb != 10 {
			t.Fatalf("%+v", l)
		}
		for range 2 {
			var v contract.Volume
			if c.must("volumes.detach", at, &v); v.Server != "" {
				t.Fatalf("%+v", v)
			}
		}
		for range 2 {
			c.must("volumes.delete", at, nil)
		}
		c.expect(t, 4)
	})
	try("the parts of a server that went away by itself", func(t *testing.T, c *azureCase) {
		var before, now contract.Server
		o := c.finish(t, c.p, NewRecord("servers.create", home, "lost", azureServer))
		_ = json.Unmarshal(o.Value, &before)
		c.cloud.Lose("node-1")
		o = c.finish(t, c.p, NewRecord("servers.create", home, "lost", azureServer))
		if _ = json.Unmarshal(o.Value, &now); o.State != contract.Done || now.Addresses.Public4 != before.Addresses.Public4 || len(now.Volumes) != 2 || now.Volumes[0].ID != before.Volumes[0].ID {
			t.Fatalf("%v %+v", o.Error, now)
		}
		c.expect(t, 5)
		c.cloud.Lose("node-1")
		c.must("servers.delete", ref(now.Ref), nil)
		c.expect(t, 2)
	})
	try("the same name again is another server", func(t *testing.T, c *azureCase) {
		last := contract.Ref{}
		for i := range 3 {
			o := c.finish(t, c.p, NewRecord("servers.create", home, "same", azureServer))
			if o.State != contract.Done || o.Resources[0].ID == last.ID {
				t.Fatalf("%v %+v", o.Error, o.Resources)
			}
			if i > 0 {
				if err := c.ask("servers.get", ref(last), nil); !protocol.Is(err, protocol.NotFound) {
					t.Fatalf("the server before answered as this one: %v", err)
				}
				c.must("servers.delete", ref(last), nil)
				c.expect(t, 5)
			}
			for _, r := range o.Resources {
				if r.Type == contract.TypeServer {
					last = r.Ref
				}
			}
			c.clean(t, c.p, o.Resources)
		}
	})
	try("something else going on is waited for", func(t *testing.T, c *azureCase) {
		busy := fakeazure.Failure{Status: 409, Code: "AnotherOperationInProgress", Message: "x"}
		later := fakeazure.Failure{Status: 429, Code: "RetryableError", Message: "x"}
		f := quickAzure
		f.Refused = map[string][]fakeazure.Failure{}
		for _, call := range []string{"put virtualNetworks", "put networkInterfaces", "put publicIPAddresses", "put virtualMachines", "put disks", "delete virtualMachines", "delete disks", "delete virtualNetworks"} {
			f.Refused[call] = []fakeazure.Failure{busy, later}
		}
		c.cloud.SetFaults(f)
		net := c.must("networks.create", azureNetwork, nil)
		made := c.must("servers.create", azureServer, nil)
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: made.Resources}, nil)
		c.must("resources.delete", contract.DeleteResourcesParams{Resources: net.Resources}, nil)
		c.expect(t, 0)
	})
}

func disksOf(names ...string) []contract.VolumeToCreate {
	out := []contract.VolumeToCreate{}
	for i, n := range names {
		out = append(out, contract.VolumeToCreate{Role: "r" + string(rune('0'+i)), Name: n, SizeGb: 10})
	}
	return out
}

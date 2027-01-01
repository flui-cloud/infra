package conformance

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/protocol"
)

type openstackCase struct{ bench[*fakeopenstack.Cloud] }

// scene is a test with a cloud of its own.
type scene struct {
	name    string
	options fakeopenstack.Options
	try     func(c *openstackCase)
}

func tryAll(t *testing.T, all []scene) {
	path := build(t, "flui-provider-openstack", swift)
	for _, one := range all {
		t.Run(one.name, func(t *testing.T) {
			t.Parallel()
			c := &openstackCase{bench[*fakeopenstack.Cloud]{t: t}}
			c.Path = path
			c.cloud, c.connection = genericCloud(t, one.options, appFile)
			c.cloud.SetFaults(quick)
			c.p = c.start(t)
			one.try(c)
		})
	}
}

// fails runs an operation that has to end badly, and deletes what it says it
// made. Nothing else may be left.
func (c *openstackCase) fails(code protocol.Code, says, method string, params any) {
	c.t.Helper()
	c.n++
	before := len(c.cloud.Things())
	o := c.finish(c.t, c.p, NewRecord(method, home, fmt.Sprintf("key-%d", c.n), params))
	if o.State != contract.Failed || o.Error == nil || o.Error.Code != code || !strings.Contains(o.Error.Message, says) {
		c.t.Fatalf("%s: %s %v", method, o.State, o.Error)
	}
	c.must("resources.delete", contract.DeleteResourcesParams{Resources: o.Resources}, nil)
	if now := c.cloud.Things(); len(now) != before {
		c.t.Fatalf("%s left something behind: %v", method, now)
	}
}

func (c *openstackCase) left(want int) {
	c.t.Helper()
	if got := c.cloud.Things(); len(got) != want {
		c.t.Fatalf("there are %d things instead of %d: %v", len(got), want, got)
	}
}

func noDisks(name string) contract.CreateServerParams {
	p := genericServer
	p.Name, p.Volumes = name, nil
	return p
}

func (c *openstackCase) server(p contract.CreateServerParams) contract.Server {
	c.t.Helper()
	var out contract.Server
	c.must("servers.create", p, &out)
	return out
}

func (c *openstackCase) answers(o contract.Server) {
	c.t.Helper()
	for _, port := range []int{22, 80, 443, 6443} {
		if !c.cloud.Reachable(o.ID, port) {
			c.t.Errorf("%s does not answer on %d", o.Name, port)
		}
	}
	if o.Addresses.Public4 == "" || len(o.Addresses.Private) != 1 || o.Addresses.Private[0].IP == o.Addresses.Public4 {
		c.t.Errorf("addresses: %+v", o.Addresses)
	}
}

func TestOpenStackServersAnswer(t *testing.T) {
	with := func(o fakeopenstack.Options, change func(*fakeopenstack.Options)) fakeopenstack.Options {
		change(&o)
		return o
	}
	none := map[string]int{"security_group": 0, "security_group_rule": 0}
	// Both is the public network of the biggest of these clouds: servers can
	// join it, and routers can lead to it.
	both := fakeopenstack.Options{Outsides: []fakeopenstack.Outside{{ID: fakeopenstack.Outer, Name: "Ext-Net", Shared: true}}}
	all := []scene{}
	for name, o := range map[string]fakeopenstack.Options{
		"floating":                       {},
		"direct":                         shared(),
		"both ways":                      both,
		"groups left out":                {Forgetful: true},
		"groups left out, direct":        with(shared(), func(o *fakeopenstack.Options) { o.Forgetful = true }),
		"no port security":               {Unguarded: true},
		"no groups":                      {Lacks: []string{"security-group"}},
		"no group allowed":               {Quotas: none, OpenDefault: true},
		"no group allowed, direct":       with(shared(), func(o *fakeopenstack.Options) { o.Quotas, o.OpenDefault = none, true }),
		"no description":                 {Lacks: []string{"standard-attr-description"}},
		"quotas kept secret":             {QuotaStatus: 403},
		"only the limits of the quotas":  {PlainQuotas: true},
		"no volumes":                     {Storage: "none"},
		"an old compute service":         {Old: true},
		"a default group that lets in":   {OpenDefault: true},
		"another name for block storage": {Storage: "volumev3"},
	} {
		all = append(all, scene{name, o, func(c *openstackCase) {
			c.answers(c.server(noDisks("node-1")))
			c.answers(c.server(noDisks("node-2")))
			var net contract.Network
			c.must("networks.create", genericNetwork, &net)
			p := noDisks("node-3")
			p.Networks = []contract.ServerNetwork{{Ref: net.Ref}}
			c.answers(c.server(p))
			var list contract.ServersResult
			c.told("servers.list", struct{}{}, &list)
			seen := []string{}
			for _, o := range list.Servers {
				seen = append(seen, o.Addresses.Public4)
			}
			slices.Sort(seen)
			if len(slices.Compact(seen)) != 3 || seen[0] == "" {
				t.Errorf("addresses: %v", seen)
			}
		}})
	}
	tryAll(t, all)
}

func TestOpenStackServers(t *testing.T) {
	zero, two := 0, 2
	plain := fakeopenstack.Options{}
	tryAll(t, []scene{
		{"what is asked of the cloud", plain, func(c *openstackCase) {
			o := c.server(genericServer)
			body := c.cloud.Bodies("servers")[0]
			script, _ := base64.StdEncoding.DecodeString(body["user_data"].(string))
			if string(script) != genericServer.Bootstrap.Script || body["key_name"] != "flui-abc" || body["config_drive"] != nil || body["flavorRef"] != "s-2" || body["imageRef"] != "i-24" {
				c.t.Errorf("%v", body)
			}
			if groups, _ := body["security_groups"].([]any); len(groups) != 1 || groups[0].(fakeopenstack.M)["name"] == c.cloud.Bodies("security-groups")[0]["id"] {
				c.t.Errorf("groups: %v", groups)
			}
			if len(body["networks"].([]any)) != 1 || o.Machine != "m1.medium" || o.Status != contract.ServerRunning || len(o.Volumes) != 2 || o.Volumes[0].Role == "" {
				c.t.Errorf("%+v", o)
			}
		}},
		{"two cards at the start", shared(), func(c *openstackCase) {
			c.server(noDisks("node-1"))
			body := c.cloud.Bodies("servers")[0]
			raw, _ := json.Marshal(body["networks"])
			if string(raw) != `[{"uuid":"networks-public"},{"uuid":"networks-standing"}]` || body["config_drive"] != true {
				c.t.Errorf("%s %v", raw, body["config_drive"])
			}
		}},
		{"the address stays after a stop", plain, func(c *openstackCase) {
			o := c.server(noDisks("node-1"))
			for _, to := range []string{"off", "on", "reboot"} {
				var now contract.Server
				c.must("servers.power", contract.PowerParams{Ref: o.Ref, To: to}, &now)
				if now.Addresses.Public4 != o.Addresses.Public4 || (now.Status == contract.ServerStopped) != (to == "off") {
					c.t.Errorf("%s: %+v", to, now)
				}
			}
			c.answers(o)
		}},
		{"a server put aside", plain, func(c *openstackCase) {
			o := c.server(noDisks("node-1"))
			c.cloud.Set("servers", o.ID, "status", "SHELVED_OFFLOADED")
			for _, to := range []string{"on", "off", "reboot"} {
				c.refused(protocol.Conflict, "shows this server as SHELVED_OFFLOADED", "servers.power", contract.PowerParams{Ref: o.Ref, To: to})
			}
			if len(c.cloud.Actions) > 0 {
				c.t.Errorf("it was touched: %v", c.cloud.Actions)
			}
		}},
		{"an address of somebody else", plain, func(c *openstackCase) {
			theirs := c.cloud.Put("floatingips", "RegionOne", "", fakeopenstack.M{"port_id": nil, "floating_ip_address": "203.0.113.77", "floating_network_id": fakeopenstack.Outer, "description": "mail"})
			o := c.server(noDisks("node-1"))
			if o.Addresses.Public4 == "203.0.113.77" {
				c.t.Error("it took an address that was free")
			}
			c.must("servers.delete", contract.RefParams{Ref: o.Ref}, nil)
			c.left(0)
			if all := c.cloud.Bodies("floatingips"); len(all) != 1 || all[0]["id"] != theirs || all[0]["port_id"] != nil {
				c.t.Errorf("%v", all)
			}
		}},
		{"an address of somebody else, where nothing is described", fakeopenstack.Options{Lacks: []string{"standard-attr-description"}}, func(c *openstackCase) {
			o := c.server(noDisks("node-1"))
			ours := c.cloud.Bodies("floatingips")[0]
			// They gave back ours, and put one of their own in its place.
			c.cloud.Forget("floatingips", ours["id"].(string))
			c.cloud.Put("floatingips", "RegionOne", "", fakeopenstack.M{"port_id": ours["port_id"], "floating_ip_address": "203.0.113.77", "floating_network_id": fakeopenstack.Outer, "description": "", "tags": []string{"mail"}})
			c.must("servers.delete", contract.RefParams{Ref: o.Ref}, nil)
			if len(c.cloud.Bodies("floatingips")) != 1 {
				c.t.Error("it gave back an address of somebody else")
			}
		}},
		{"an address of somebody else in the place of ours, where nothing is described", fakeopenstack.Options{Lacks: []string{"standard-attr-description"}}, func(c *openstackCase) {
			o := c.server(noDisks("node-1"))
			ours := c.cloud.Bodies("floatingips")[0]
			theirs := c.cloud.Put("floatingips", "RegionOne", "", fakeopenstack.M{"port_id": ours["port_id"], "floating_ip_address": "203.0.113.77", "floating_network_id": fakeopenstack.Outer, "description": ""})
			c.cloud.Set("floatingips", ours["id"].(string), "port_id", nil)
			c.must("servers.delete", contract.RefParams{Ref: o.Ref}, nil)
			if all := c.cloud.Bodies("floatingips"); len(all) != 1 || all[0]["id"] != theirs {
				c.t.Errorf("%v", all)
			}
		}},
		{"the default group stays as it is", plain, func(c *openstackCase) {
			before, _ := json.Marshal(c.cloud.Bodies("security-groups")[0])
			o := c.server(noDisks("node-1"))
			c.must("networks.create", genericNetwork, nil)
			c.must("servers.delete", contract.RefParams{Ref: o.Ref}, nil)
			if after, _ := json.Marshal(c.cloud.Bodies("security-groups")[0]); string(after) != string(before) {
				c.t.Errorf("%s\n%s", before, after)
			}
		}},
		{"deleted in the dashboard", plain, func(c *openstackCase) {
			o := c.server(fromVolume())
			c.cloud.Forget("servers", o.ID)
			c.left(2)
			var found contract.FindResult
			c.told("resources.find", contract.FindParams{Installation: home}, &found)
			if len(found.Resources) != 2 || found.Resources[0].Type != contract.TypeAddress {
				c.t.Fatalf("%+v", found.Resources)
			}
			c.must("resources.delete", contract.DeleteResourcesParams{Resources: found.Resources[:1]}, nil)
			c.left(1)
		}},
		{"deleted in the dashboard, then here", plain, func(c *openstackCase) {
			o := c.server(noDisks("node-1"))
			c.cloud.Forget("servers", o.ID)
			c.must("servers.delete", contract.RefParams{Ref: o.Ref}, nil)
			c.left(0)
		}},
		{"its data stays", plain, func(c *openstackCase) {
			o := c.server(fromVolume())
			if len(o.Volumes) != 1 || o.Volumes[0].Role != "shared" {
				c.t.Fatalf("%+v", o.Volumes)
			}
			var list contract.VolumesResult
			c.told("volumes.list", struct{}{}, &list)
			if len(list.Volumes) != 1 || list.Volumes[0].Server != o.ID || list.Volumes[0].SizeGb != 20 {
				c.t.Errorf("%+v", list.Volumes)
			}
			c.must("servers.delete", contract.RefParams{Ref: o.Ref}, nil)
			c.left(1)
		}},
		{"the system of a server is not a volume", plain, func(c *openstackCase) {
			c.server(fromVolume())
			root := c.cloud.Bodies("volumes")[0]
			if root["size"] != 40.0 || root["imageRef"] != "i-24" {
				c.t.Errorf("%v", root)
			}
			c.refused(protocol.InvalidRequest, "goes with the server", "volumes.delete", contract.RefParams{Ref: contract.Ref{ID: root["id"].(string), Location: "RegionOne"}})
		}},
		{"volumes", fakeopenstack.Options{Zones: []string{"storage-1"}}, func(c *openstackCase) {
			o := c.server(genericServer)
			ref := o.Volumes[0].Ref
			var v contract.Volume
			c.must("volumes.expand", contract.ExpandVolumeParams{Ref: ref, SizeGb: 30}, &v)
			if v.SizeGb != 30 || v.Server != o.ID {
				c.t.Errorf("%+v", v)
			}
			c.refused(protocol.Conflict, "still in use", "volumes.delete", contract.RefParams{Ref: ref})
			c.must("volumes.detach", contract.RefParams{Ref: ref}, nil)
			c.must("volumes.delete", contract.RefParams{Ref: ref}, nil)
			c.left(3)
		}},
		{"volumes that only grow when free", fakeopenstack.Options{Offline: true}, func(c *openstackCase) {
			o := c.server(genericServer)
			grow := contract.ExpandVolumeParams{Ref: o.Volumes[0].Ref, SizeGb: 30}
			c.refused(protocol.NotSupported, "cannot enlarge a disk in use", "volumes.expand", grow)
			c.must("volumes.detach", contract.RefParams{Ref: grow.Ref}, nil)
			c.must("volumes.expand", grow, nil)
		}},
		{"no address left", fakeopenstack.Options{Free: &zero}, func(c *openstackCase) {
			c.fails(protocol.Capacity, "no free address left", "servers.create", noDisks("node-1"))
			c.fails(protocol.Capacity, "no free address left", "networks.create", genericNetwork)
		}},
		{"addresses come back", fakeopenstack.Options{Free: &two}, func(c *openstackCase) {
			for range 4 {
				o := c.server(noDisks("node-1"))
				c.must("servers.delete", contract.RefParams{Ref: o.Ref}, nil)
			}
			if two != 2 {
				c.t.Errorf("%d addresses left", two)
			}
		}},
		{"no more addresses allowed", fakeopenstack.Options{Quotas: map[string]int{"floatingip": 1}}, func(c *openstackCase) {
			c.server(noDisks("node-1"))
			c.refused(protocol.Quota, "1 of 1 floating IPs", "servers.create", noDisks("node-2"))
		}},
		{"no more servers allowed", fakeopenstack.Options{Limits: fakeopenstack.M{"maxTotalInstances": 1}}, func(c *openstackCase) {
			c.server(noDisks("node-1"))
			c.refused(protocol.Quota, "1 of 1 servers", "servers.create", noDisks("node-2"))
		}},
		{"no machine without a disk where there are no volumes", fakeopenstack.Options{Storage: "none"}, func(c *openstackCase) {
			p := noDisks("node-1")
			p.Machine = "b.medium"
			c.refused(protocol.InvalidRequest, "no volumes to start from", "servers.create", p)
			c.refused(protocol.InvalidRequest, "has no volumes", "servers.create", genericServer)
		}},
		{"a cloud that is full", plain, func(c *openstackCase) {
			f := quick
			f.NoRoom = true
			c.cloud.SetFaults(f)
			c.fails(protocol.Capacity, "no room for this machine", "servers.create", noDisks("node-1"))
			c.fails(protocol.Capacity, "no room for this machine", "servers.create", fromVolume())
		}},
		{"what cannot be asked", plain, func(c *openstackCase) {
			for says, change := range map[string]func(*contract.CreateServerParams){
				"needs a private network made by Flui": func(p *contract.CreateServerParams) { p.Networks = nil },
				"have to be in the same location":      func(p *contract.CreateServerParams) { p.Networks[0].Ref.Location = "Elsewhere" },
				"no network with that id":              func(p *contract.CreateServerParams) { p.Networks[0].Ref.ID = "unknown" },
				"was not made by Flui":                 func(p *contract.CreateServerParams) { p.Networks[0].Ref.ID = fakeopenstack.Outer },
				"firewall on the server":               func(p *contract.CreateServerParams) { p.Firewalls = []contract.Ref{{ID: "x"}} },
				"is not offered in RegionOne":          func(p *contract.CreateServerParams) { p.Machine = "compute-fast" },
				"Ubuntu 24.04 and 22.04":               func(p *contract.CreateServerParams) { p.Image.Version = "20.04" },
				"cannot use Nowhere":                   func(p *contract.CreateServerParams) { p.Location = "Nowhere" },
				"too long for this cloud by 1 bytes": func(p *contract.CreateServerParams) {
					p.Bootstrap = &contract.Bootstrap{Script: "#!" + strings.Repeat("x", 48999)}
				},
				"start with #!": func(p *contract.CreateServerParams) { p.Bootstrap = &contract.Bootstrap{Script: "echo"} },
			} {
				p := noDisks("node-1")
				p.Networks = slices.Clone(p.Networks)
				change(&p)
				c.refused(protocol.InvalidRequest, says, "servers.create", p)
			}
			p := noDisks("node-1")
			p.Bootstrap = &contract.Bootstrap{Script: "#!" + strings.Repeat("x", 48998)}
			c.server(p)
		}},
		{"console", plain, func(c *openstackCase) { c.console("https://console.example/vnc") }},
		{"another console", fakeopenstack.Options{Spice: true}, func(c *openstackCase) { c.console("https://console.example/spice") }},
	})
}

func (c *openstackCase) console(want string) {
	o := c.server(noDisks("node-1"))
	var url contract.ConsoleURL
	c.told("console.url", contract.RefParams{Ref: o.Ref}, &url)
	var out contract.ConsoleOutput
	c.told("console.output", contract.ConsoleParams{Ref: o.Ref}, &out)
	if url.URL != want || !strings.Contains(out.Text, "Cloud-init finished") {
		c.t.Errorf("%+v %+v", url, out)
	}
	c.must("servers.power", contract.PowerParams{Ref: o.Ref, To: "off"}, nil)
	if err := c.ask("console.url", contract.RefParams{Ref: o.Ref}, nil); !protocol.Is(err, protocol.Conflict) {
		c.t.Errorf("a server that is off: %v", err)
	}
}

package conformance

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/protocol"
)

const fakeOuter = fakeopenstack.Outer

var ephemeral = regexp.MustCompile(`"(id|tags|created_at|name)":("[^"]*"|\[[^\]]*\]|null),?`)

// shape is everything of a kind made for a network, without what is different
// every time.
func (c *openstackCase) shape(kind, network, installation, key string) string {
	out := []string{}
	for _, body := range c.cloud.Bodies(kind) {
		raw, _ := json.Marshal(body)
		if !strings.Contains(string(raw), installation) {
			continue
		}
		name, _ := json.Marshal(body["name"])
		line := "name " + string(name) + " " + ephemeral.ReplaceAllString(string(raw), "")
		// The groups of a network come with rules that name them.
		line = regexp.MustCompile(`security-groups-\d+`).ReplaceAllString(line, "G")
		out = append(out, strings.NewReplacer(network, "N", installation, "I", key, "K").Replace(line))
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func TestOpenStackNetworks(t *testing.T) {
	plain := fakeopenstack.Options{}
	outside := func(all ...fakeopenstack.Outside) fakeopenstack.Options { return fakeopenstack.Options{Outsides: all} }
	two := outside(fakeopenstack.Outside{ID: fakeOuter, Name: "internet"}, fakeopenstack.Outside{ID: "networks-office", Name: "office"})
	all := []scene{
		{"delete with somebody else inside", plain, func(c *openstackCase) {
			net := c.network()
			c.cloud.Visit(net.ID)
			r := NewRecord("networks.delete", home, "gone", contract.RefParams{Ref: net.Ref})
			for range 5 {
				if _, err := r.Advance(c.p, c.connection, 20e9); !protocol.Is(err, protocol.Conflict) || !strings.Contains(err.Error(), "still connected") {
					c.t.Fatalf("%v", err)
				}
			}
			c.left(5)
		}},
		{"delete with an address of somebody else", plain, func(c *openstackCase) {
			net := c.network()
			c.cloud.Visit(net.ID)
			router := c.cloud.Bodies("routers")[1]["id"].(string)
			o := c.finish(c.t, c.p, NewRecord("resources.delete", home, "gone", contract.DeleteResourcesParams{Resources: []contract.Resource{
				{Ref: contract.Ref{ID: router, Location: "RegionOne"}, Type: contract.TypeGateway}}}))
			if o.State != contract.Failed || !strings.Contains(o.Error.Message, "203.0.113.200") {
				c.t.Errorf("%v", o.Error)
			}
			c.left(5)
		}},
		{"delete when half is gone", plain, func(c *openstackCase) {
			net := c.network()
			c.cloud.Forget("networks", net.ID)
			c.must("networks.delete", contract.RefParams{Ref: net.Ref}, nil)
			c.left(0)
			c.must("networks.delete", contract.RefParams{Ref: net.Ref}, nil)
		}},
		{"another range", plain, func(c *openstackCase) { c.anotherRange(true) }},
		{"another range, direct", shared(), func(c *openstackCase) { c.anotherRange(false) }},
		{"join and leave", plain, func(c *openstackCase) { c.joinAndLeave() }},
		{"only the ones of the project", outside(fakeopenstack.Outside{ID: fakeOuter, Name: "Ext-Net", Shared: true}, fakeopenstack.Outside{Name: "Ext-Net-Baremetal", ID: "networks-metal", Inner: true, Shared: true, Range: "198.51.100.0/24"}), func(c *openstackCase) {
			var list contract.NetworksResult
			c.told("networks.list", struct{}{}, &list)
			if len(list.Networks) != 1 || list.Networks[0].ID != fakeopenstack.Standing {
				c.t.Errorf("%+v", list.Networks)
			}
			c.answers(c.server(noDisks("node-1")))
		}},
		{"a range of the public network", outside(fakeopenstack.Outside{ID: fakeOuter, Name: "public", Shared: true, Range: "10.0.0.0/8"}), func(c *openstackCase) {
			c.refused(protocol.InvalidRequest, "overlaps the public network", "networks.create", genericNetwork)
		}},
		{"a range of the public network, which is hidden", outside(fakeopenstack.Outside{ID: fakeOuter, Name: "public", Range: "10.0.0.0/8"}), func(c *openstackCase) {
			c.fails(protocol.InvalidRequest, "overlaps the public network", "networks.create", genericNetwork)
		}},
		{"more than one public network", two, func(c *openstackCase) {
			c.refused(protocol.InvalidRequest, "the one to use: internet, office.", "networks.create", genericNetwork)
			c.refused(protocol.InvalidRequest, "", "networks.create", contract.CreateNetworkParams{Name: "n", Range: "10.0.0.1/16", Location: "RegionOne"})
			for _, name := range []string{"office", "networks-office"} {
				c.connection.Settings["publicNetwork"] = name
				c.network()
				if at := c.cloud.Bodies("routers"); at[len(at)-1]["external_gateway_info"].(fakeopenstack.M)["network_id"] != "networks-office" {
					c.t.Errorf("%v", at[len(at)-1])
				}
				c.must("networks.delete", contract.RefParams{Ref: c.find("net-1")}, nil)
			}
			c.connection.Settings["publicNetwork"] = "elsewhere"
			c.refused(protocol.InvalidRequest, "no public network called elsewhere. Write one of these: internet, office.", "networks.create", genericNetwork)
		}},
		{"two public networks of one name", outside(fakeopenstack.Outside{ID: fakeOuter, Name: "internet"}, fakeopenstack.Outside{ID: "networks-other", Name: "internet"}), func(c *openstackCase) {
			c.connection.Settings["publicNetwork"] = "internet"
			c.refused(protocol.InvalidRequest, "More than one public network is called internet. Write the id of one of these: internet (networks-other), internet (networks-public)", "networks.create", genericNetwork)
		}},
		{"only a shared network", fakeopenstack.Options{Outsides: []fakeopenstack.Outside{{ID: fakeOuter, Name: "provider", Inner: true, Shared: true}}}, func(c *openstackCase) {
			c.refused(protocol.InvalidRequest, "gives servers a public address, write it in External network: provider", "networks.create", genericNetwork)
			c.connection.Settings["publicNetwork"] = "provider"
			p := noDisks("node-1")
			p.Networks = []contract.ServerNetwork{{Ref: c.network().Ref}}
			if o := c.server(p); !strings.HasPrefix(o.Addresses.Public4, "203.0.113.") || len(o.Addresses.Private) != 1 {
				c.t.Errorf("%+v", o.Addresses)
			}
		}},
		{"no public network", fakeopenstack.Options{Outsides: []fakeopenstack.Outside{}, Alone: true}, func(c *openstackCase) {
			c.refused(protocol.NotSupported, "no public network this project can see", "networks.create", genericNetwork)
		}},
		{"direct by choice", outside(fakeopenstack.Outside{ID: fakeOuter, Name: "Ext-Net", Shared: true}), func(c *openstackCase) {
			c.connection.Settings["publicAddresses"] = "direct"
			net := c.network()
			c.left(4)
			c.connection.Settings["publicAddresses"] = ""
			p := noDisks("node-1")
			p.Networks = []contract.ServerNetwork{{Ref: net.Ref}}
			c.answers(c.server(p))
			c.left(5)
		}},
		{"direct where it cannot be", plain, func(c *openstackCase) {
			c.connection.Settings["publicAddresses"] = "direct"
			c.refused(protocol.InvalidRequest, "does not let servers join public", "networks.create", genericNetwork)
			c.connection.Settings["publicAddresses"] = "both"
			c.refused(protocol.InvalidRequest, "Write floating or direct", "networks.create", genericNetwork)
		}},
		{"direct on private addresses", fakeopenstack.Options{Lacks: []string{"router"}, Outsides: []fakeopenstack.Outside{{ID: fakeOuter, Name: "office", Shared: true, Range: "172.20.0.0/16"}}}, func(c *openstackCase) {
			c.refused(protocol.NotSupported, "are private ones", "networks.create", genericNetwork)
		}},
		{"no routers allowed", fakeopenstack.Options{Quotas: map[string]int{"router": 0}, Alone: true}, func(c *openstackCase) {
			c.refused(protocol.NotSupported, "the project may have no routers", "networks.create", genericNetwork)
		}},
		{"a default group that lets nobody in", fakeopenstack.Options{Quotas: map[string]int{"security_group": 0}}, func(c *openstackCase) {
			c.refused(protocol.NotSupported, "the default security group blocks them", "networks.create", genericNetwork)
			c.refused(protocol.NotSupported, "the default security group blocks them", "servers.create", noDisks("node-1"))
		}},
		{"started over with every group used", fakeopenstack.Options{Quotas: map[string]int{"security_group": 2}, Alone: true}, func(c *openstackCase) {
			for range 2 {
				if o := c.finish(c.t, c.p, NewRecord("networks.create", home, "same", genericNetwork)); o.State != contract.Done {
					c.t.Fatalf("%v", o.Error)
				}
				c.left(5)
			}
		}},
		{"a group limit nobody tells", fakeopenstack.Options{Quotas: map[string]int{"security_group": 0}, QuotaStatus: 404}, func(c *openstackCase) {
			c.fails(protocol.NotSupported, "the default security group blocks them", "networks.create", genericNetwork)
		}},
	}
	for name, o := range map[string]fakeopenstack.Options{"floating": plain, "direct": shared(), "no description": {Lacks: []string{"standard-attr-description"}}} {
		all = append(all, scene{"the standing network is like ours, " + name, o, func(c *openstackCase) {
			var net contract.Network
			c.must("networks.create", contract.CreateNetworkParams{Name: "standing-two", Range: "10.9.1.0/24", Location: "RegionOne"}, &net)
			for _, kind := range []string{"networks", "subnets", "security-groups", "routers"} {
				ours := strings.ReplaceAll(c.shape(kind, net.ID, home, "key-1"), "standing-two", "standing")
				if theirs := c.shape(kind, fakeopenstack.Standing, "installation-standing", "key-standing"); ours != theirs || ours == "" && (kind != "routers" || name != "direct") {
					c.t.Errorf("%s\n%s\n%s", kind, ours, theirs)
				}
			}
		}})
	}
	tryAll(t, all)
}

func (c *openstackCase) network() contract.Network {
	c.t.Helper()
	var out contract.Network
	c.must("networks.create", genericNetwork, &out)
	return out
}

func (c *openstackCase) find(name string) contract.Ref {
	c.t.Helper()
	var list contract.NetworksResult
	c.told("networks.list", struct{}{}, &list)
	for _, n := range list.Networks {
		if n.Name == name {
			return n.Ref
		}
	}
	c.t.Fatalf("no network called %s", name)
	return contract.Ref{}
}

func (c *openstackCase) anotherRange(routed bool) {
	net := c.network()
	more := contract.ChangeSubnetParams{Ref: net.Ref, Subnet: contract.SubnetParams{Range: "10.0.3.0/24", Location: "RegionOne"}}
	var now contract.Network
	for range 2 {
		c.must("networks.addSubnet", more, &now)
		if len(now.Subnets) != 3 || (now.Subnets[2].Gateway != "") != routed {
			c.t.Fatalf("%+v", now.Subnets)
		}
	}
	p := noDisks("node-1")
	p.Networks = []contract.ServerNetwork{{Ref: net.Ref}}
	o := c.server(p)
	c.answers(o)
	first := more
	first.Subnet.Range = "10.0.1.0/24"
	c.refused(protocol.Conflict, "still has an address in this range", "networks.deleteSubnet", first)
	c.answers(o)
	c.must("networks.deleteSubnet", more, &now)
	c.must("networks.deleteSubnet", more, &now)
	if len(now.Subnets) != 2 {
		c.t.Errorf("%+v", now.Subnets)
	}
	c.must("servers.delete", contract.RefParams{Ref: o.Ref}, nil)
	c.must("networks.delete", contract.RefParams{Ref: net.Ref}, nil)
	c.left(0)
}

func (c *openstackCase) joinAndLeave() {
	net, o := c.network(), c.server(noDisks("node-1"))
	at := contract.ServerNetworkParams{Ref: net.Ref, Server: o.Ref}
	var now contract.Server
	c.must("networks.attachServer", at, &now)
	if len(now.Addresses.Private) != 2 || now.Addresses.Public4 != o.Addresses.Public4 {
		c.t.Errorf("%+v", now.Addresses)
	}
	held := 0
	for _, p := range c.cloud.Bodies("ports") {
		if groups := fmt.Sprint(p["security_groups"]); p["device_id"] == o.ID && p["network_id"] == net.ID && strings.Count(groups, "security-groups-") == 2 {
			held++
		}
	}
	if held != 1 {
		c.t.Error("the new card did not get the group of its network")
	}
	c.must("networks.detachServer", at, &now)
	if len(now.Addresses.Private) != 1 {
		c.t.Errorf("%+v", now.Addresses)
	}
	at.Ref = contract.Ref{ID: fakeopenstack.Standing, Location: "RegionOne"}
	c.refused(protocol.InvalidRequest, "comes through this network", "networks.detachServer", at)
	c.answers(o)
}

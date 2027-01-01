package fakeopenstack

import (
	"net/http"
	"slices"
	"strings"
	"time"
)

var plainFlavors = []M{
	{"id": "s-1", "name": "m1.small", "vcpus": 1, "ram": 2048, "disk": 20},
	{"id": "s-2", "name": "m1.medium", "vcpus": 2, "ram": 4096, "disk": 40},
	{"id": "s-3", "name": "b.medium", "vcpus": 2, "ram": 4096, "disk": 0},
	{"id": "s-4", "name": "c.dedicated", "vcpus": 4, "ram": 8192, "disk": 80, "extra_specs": M{"hw:cpu_policy": "dedicated"}},
	{"id": "s-5", "name": "compute-fast", "vcpus": 8, "ram": 65536, "disk": 100, "extra_specs": M{"pci_passthrough:alias": "a100:1"}},
	{"id": "s-6", "name": "g1.gpu.large", "vcpus": 8, "ram": 65536, "disk": 100},
	{"id": "s-7", "name": "win.medium", "vcpus": 2, "ram": 4096, "disk": 60},
}

var plainImages = []M{
	{"id": "i-24", "name": "ubuntu-24.04-server", "status": "active", "visibility": "public", "os_distro": "ubuntu", "os_version": "24.04", "min_disk": 8, "min_ram": 512, "created_at": "2026-06-01T00:00:00Z"},
	{"id": "i-22", "name": "Ubuntu 22.04", "status": "active", "visibility": "public", "min_disk": 0, "created_at": "2026-06-01T00:00:00Z"},
	{"id": "i-gpu", "name": "Ubuntu 24.04 - NVIDIA - v580", "status": "active", "visibility": "public", "min_disk": 0, "created_at": "2026-09-01T00:00:00Z"},
	{"id": "i-debian", "name": "Debian 12", "status": "active", "visibility": "public", "min_disk": 0, "created_at": "2026-06-01T00:00:00Z"},
}

func pick(all []M, id any) M {
	for _, one := range all {
		if one["id"] == id {
			return one
		}
	}
	return nil
}

func (c *Cloud) instance(t *thing) M {
	out := M{"id": t.id, "name": t.body["name"], "metadata": t.body["metadata"], "created": t.made.UTC(), "updated": t.made.UTC().Format(time.RFC3339), "flavor": M{"id": t.body["flavorRef"]},
		"OS-EXT-AZ:availability_zone": "", "status": "BUILD", "addresses": M{}, "image": "", "os-extended-volumes:volumes_attached": []M{}}
	if ref, _ := t.body["imageRef"].(string); ref != "" {
		out["image"] = M{"id": ref}
	}
	if !c.ready(t) {
		return out
	}
	out["OS-EXT-AZ:availability_zone"] = Zone
	if t.body["broken"] == true {
		out["status"], out["fault"] = "ERROR", M{"code": 500, "message": "No valid host was found. There are not enough hosts available."}
		return out
	}
	disks := []M{}
	for _, v := range c.things {
		if v.kind == "volumes" && v.body["server"] == t.id {
			disks = append(disks, M{"id": v.id})
		}
	}
	out["status"], out["os-extended-volumes:volumes_attached"] = t.body["status"], disks
	return out
}

func (c *Cloud) instances(base string) {
	c.read(base+"/limits", func(r *http.Request) (int, any) {
		l := M{"maxTotalCores": 20, "totalCoresUsed": 0, "maxTotalInstances": 10, "totalInstancesUsed": c.used(r.PathValue("region"), "server"), "maxTotalRAMSize": 51200, "totalRAMUsed": 0}
		for k, v := range c.generic.Limits {
			l[k] = v
		}
		return 200, M{"limits": M{"absolute": l}}
	})
	c.read(base+"/flavors/detail", func(r *http.Request) (int, any) {
		asks := r.Header.Get("OpenStack-API-Version") == "compute 2.61"
		if asks && c.generic.Old {
			return 406, M{"computeFault": M{"code": 406, "message": "Version 2.61 is not supported by the API. Minimum is 2.1 and maximum is 2.53."}}
		}
		out := []M{}
		for _, f := range c.generic.Flavors {
			one := M{}
			for k, v := range f {
				if asks || k != "extra_specs" {
					one[k] = v
				}
			}
			out = append(out, one)
		}
		return 200, M{"flavors": out}
	})
	c.read(base+"/servers/detail", func(r *http.Request) (int, any) {
		all := slices.DeleteFunc(c.all("servers", r.PathValue("region")), func(t *thing) bool { return t.body["status"] == "SOFT_DELETED" })
		return c.page(r, "servers", all, c.instance)
	})
	c.one(base+"/servers", "servers", "server", c.instance)
	c.write("POST "+base+"/servers", func(r *http.Request, in M) (int, any) { return c.boot(r.PathValue("region"), in["server"].(M)) })
	c.write("DELETE "+base+"/servers/{id}", func(r *http.Request, _ M) (int, any) {
		t := c.find("servers", r, "id")
		if t == nil {
			return 404, notFound
		}
		if c.generic.Keeps {
			t.body["status"] = "SOFT_DELETED"
			return 204, nil
		}
		c.gone(t)
		return 204, nil
	})
	c.write("POST "+base+"/servers/{id}/action", func(r *http.Request, in M) (int, any) {
		t := c.find("servers", r, "id")
		if t == nil {
			return 404, notFound
		}
		for name := range in {
			switch name {
			case "os-getConsoleOutput":
				return 200, M{"output": healthy}
			case "os-start":
				t.body["status"] = "ACTIVE"
			case "os-stop":
				t.body["status"] = "SHUTOFF"
			case "forceDelete":
				c.gone(t)
			}
			c.Actions = append(c.Actions, name)
		}
		return 202, nil
	})
	c.write("POST "+base+"/servers/{id}/remote-consoles", func(_ *http.Request, in M) (int, any) {
		want, way := "novnc", "vnc"
		if c.generic.Spice {
			want, way = "spice-html5", "spice"
		}
		if in["remote_console"].(M)["type"] != want {
			return refuse(400, "Unavailable console type.")
		}
		return 200, M{"remote_console": M{"protocol": way, "type": want, "url": "https://console.example/" + way}}
	})
}

// boot refuses what the compute service refuses.
func (c *Cloud) boot(region string, s M) (int, any) {
	flavor, disk := pick(c.generic.Flavors, s["flavorRef"]), (*thing)(nil)
	if list, _ := s["block_device_mapping_v2"].([]any); len(list) == 1 {
		disk = c.byID("volumes", list[0].(M)["uuid"])
		if disk == nil || !c.ready(disk) || disk.body["server"] != nil {
			return refuse(400, "Block Device Mapping is Invalid: failed to get volume.")
		}
		if disk.body["imageRef"] == nil {
			return refuse(400, "Block Device is not bootable.")
		}
	}
	size, _ := flavor["disk"].(int)
	if disk == nil {
		image := pick(c.generic.Images, s["imageRef"])
		least, _ := image["min_disk"].(int)
		switch {
		case image == nil:
			return refuse(400, "Can not find requested image")
		case size == 0:
			return 403, M{"forbidden": M{"code": 403, "message": "Only volume-backed servers are allowed for flavors with zero disk."}}
		case size < least:
			return refuse(400, "Flavor's disk is too small for requested image.")
		}
	}
	if text, _ := s["user_data"].(string); len(text) > 65535 {
		return refuse(400, "Invalid input for field/attribute user_data.")
	}
	if key, sent := s["key_name"]; sent && c.byID("keypairs", key) == nil {
		return refuse(400, "Invalid key_name provided.")
	}
	if z, sent := s["availability_zone"]; sent && z != Zone {
		return refuse(400, "The requested availability zone is not available")
	}
	asked, _ := s["security_groups"].([]any)
	wanted, _ := s["networks"].([]any)
	if len(wanted) == 0 {
		return refuse(409, "Multiple possible networks found, use a Network ID to be more specific.")
	}
	on := []*thing{}
	for _, one := range wanted {
		n := c.byID("networks", one.(M)["uuid"])
		switch {
		case n == nil || !c.shown(n):
			return refuse(400, "Network could not be found.")
		case n.body["router:external"] == true && n.body["shared"] != true:
			return 403, M{"forbidden": M{"code": 403, "message": "It is not allowed to create an interface on external network " + n.id}}
		case len(c.subnetsOf(n.id)) == 0:
			return refuse(400, "Network "+n.id+" requires a subnet in order to boot instances on.")
		case c.generic.Unguarded && len(asked) > 0:
			return refuse(400, "Network requires port_security_enabled and subnet associated in order to apply security groups.")
		}
		on = append(on, n)
	}
	groups, refused := c.held(region, asked)
	if refused != "" {
		return refuse(400, "Security group "+refused+" not found for project "+Project+".")
	}
	s["status"], s["broken"] = "ACTIVE", c.faults.NoRoom
	t := c.add("servers", region, s["name"].(string), s)
	for _, n := range on {
		c.port(n, c.subnetsOf(n.id)[0], t.id, "compute:"+Zone).body["security_groups"] = groups
	}
	if disk != nil {
		disk.body["server"], disk.body["root"] = t.id, true
	}
	return 202, M{"server": M{"id": t.id}}
}

// held are the groups a new port gets: the default one when nobody says.
func (c *Cloud) held(region string, asked []any) ([]any, string) {
	out := []any{}
	if c.generic.Unguarded || !c.has("security-group") {
		return out, ""
	}
	if c.generic.Forgetful {
		asked = nil
	}
	for _, one := range asked {
		id, _ := one.(M)["name"].(string)
		if g := c.byID("security-groups", id); g == nil || g.region != region {
			return nil, id
		}
		out = append(out, id)
	}
	if len(out) == 0 {
		for _, g := range c.things {
			if g.kind == "security-groups" && g.region == region && g.body["name"] == "default" {
				out = append(out, g.id)
			}
		}
	}
	return out, ""
}

// gone takes away a server with its cards and its system. An address it had
// stays, with nothing behind it.
func (c *Cloud) gone(t *thing) {
	cards := []string{}
	for _, p := range c.things {
		if p.kind == "ports" && p.body["device_id"] == t.id {
			cards = append(cards, p.id)
		}
	}
	for _, f := range c.things {
		if at, _ := f.body["port_id"].(string); f.kind == "floatingips" && slices.Contains(cards, at) {
			f.body["port_id"], f.body["router_id"] = nil, nil
		}
	}
	c.things = slices.DeleteFunc(c.things, func(o *thing) bool {
		return o == t || slices.Contains(cards, o.id) || o.kind == "volumes" && o.body["server"] == t.id && o.body["root"] == true
	})
	for _, v := range c.things {
		if v.kind == "volumes" && v.body["server"] == t.id {
			v.body["server"] = nil
		}
	}
}

// cards are the connections of a server made after it.
func (c *Cloud) cards(base string) {
	c.write("POST "+base+"/servers/{id}/os-interface", func(r *http.Request, in M) (int, any) {
		t := c.find("servers", r, "id")
		if t == nil {
			return 404, notFound
		}
		if !c.ready(t) {
			return refuse(409, "Cannot 'attach_interface' instance while it is in vm_state building")
		}
		n := c.byID("networks", in["interfaceAttachment"].(M)["net_id"])
		if n == nil {
			return refuse(400, "Network could not be found.")
		}
		p := c.port(n, c.subnetsOf(n.id)[0], t.id, "compute:"+Zone)
		p.body["security_groups"], _ = c.held(t.region, nil)
		return 200, M{"interfaceAttachment": M{"port_id": p.id, "net_id": n.id}}
	})
	c.write("DELETE "+base+"/servers/{id}/os-interface/{port}", func(r *http.Request, _ M) (int, any) {
		p := c.find("ports", r, "port")
		if p == nil || !strings.HasPrefix(p.body["device_owner"].(string), "compute:") {
			return 404, notFound
		}
		c.drop(p)
		return 202, nil
	})
}

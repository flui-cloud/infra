package fakegoogle

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
)

func (c *Cloud) disks() {
	c.change("POST "+base+"zones/{zone}/disks", "create disk", c.making("disks", func(_ string, body M) *Failure {
		least := map[string]int{"pd-balanced": 10, "hyperdisk-balanced": 4}[last(text(body["type"]))]
		if least == 0 || number(body["sizeGb"]) < least {
			return invalid("'resource.sizeGb': '%v'", body["sizeGb"])
		}
		return nil
	}))
	c.change("POST "+base+"zones/{zone}/disks/{name}/resize", "grow disk", c.on("disks", func(t *thing, _ *http.Request, body M) *Failure {
		if number(body["sizeGb"]) <= number(t.f["sizeGb"]) {
			return invalid("'sizeGb': a disk only grows")
		}
		t.f["sizeGb"] = body["sizeGb"]
		return nil
	}))
	c.change("DELETE "+base+"zones/{zone}/disks/{name}", "delete disk", c.on("disks", func(t *thing, _ *http.Request, _ M) *Failure {
		if users := c.users(t); len(users) > 0 {
			return used(t, users[0])
		}
		c.drop(t)
		return nil
	}))
}

func (c *Cloud) servers() {
	c.change("POST "+base+"zones/{zone}/instances", "create server", c.making("instances", c.server))
	c.change("DELETE "+base+"zones/{zone}/instances/{name}", "delete server", c.on("instances", func(t *thing, _ *http.Request, _ M) *Failure {
		for _, d := range list(t.f["disks"]) {
			if fields(d)["autoDelete"] == true {
				c.drop(c.linked(fields(d)["source"]))
			}
		}
		c.drop(t)
		return nil
	}))
	for call, to := range map[string]string{"start": "RUNNING", "stop": "TERMINATED", "reset": "RUNNING"} {
		c.change("POST "+base+"zones/{zone}/instances/{name}/"+call, call+" server", c.on("instances", func(t *thing, _ *http.Request, _ M) *Failure {
			t.f["status"] = to
			ways := list(nic(t)["accessConfigs"])
			if len(ways) == 0 || c.fixed(address(t)) {
				return nil
			}
			// An ordinary address does not outlive a stop.
			switch call {
			case "stop":
				delete(fields(ways[0]), "natIP")
			case "start":
				fields(ways[0])["natIP"] = c.free()
			}
			return nil
		}))
	}
	c.change("POST "+base+"zones/{zone}/instances/{name}/setTags", "tag server", c.on("instances", func(t *thing, _ *http.Request, body M) *Failure {
		if body["fingerprint"] != fields(t.f["tags"])["fingerprint"] {
			return &Failure{412, "conditionNotMet", "Supplied fingerprint does not match current metadata fingerprint."}
		}
		t.f["tags"] = M{"items": body["items"], "fingerprint": c.print()}
		return nil
	}))
	c.change("POST "+base+"zones/{zone}/instances/{name}/detachDisk", "detach disk", c.on("instances", func(t *thing, r *http.Request, _ M) *Failure {
		before := list(t.f["disks"])
		after := slices.DeleteFunc(slices.Clone(before), func(d any) bool { return fields(d)["deviceName"] == r.URL.Query().Get("deviceName") })
		if len(after) == len(before) {
			return invalid("'deviceName': no such disk")
		}
		t.f["disks"] = after
		return nil
	}))
	c.change("POST "+base+"zones/{zone}/instances/{name}/deleteAccessConfig", "take address", c.on("instances", func(t *thing, r *http.Request, _ M) *Failure {
		ways := list(nic(t)["accessConfigs"])
		if len(ways) == 0 || fields(ways[0])["name"] != r.URL.Query().Get("accessConfig") || nic(t)["name"] != r.URL.Query().Get("networkInterface") {
			return invalid("'accessConfig': no such one")
		}
		delete(nic(t), "accessConfigs")
		return nil
	}))
	c.change("POST "+base+"zones/{zone}/instances/{name}/addAccessConfig", "give address", c.on("instances", func(t *thing, r *http.Request, body M) *Failure {
		if len(list(nic(t)["accessConfigs"])) > 0 || nic(t)["name"] != r.URL.Query().Get("networkInterface") {
			return invalid("'networkInterface': at most one access config currently supported")
		}
		if failure := c.reach(body, t.where); failure != nil {
			return failure
		}
		nic(t)["accessConfigs"] = []any{body}
		return nil
	}))
}

func (c *Cloud) fixed(ip string) bool {
	return slices.ContainsFunc(c.things, func(t *thing) bool { return t.kind == "addresses" && t.f["address"] == ip && ip != "" })
}

// reach gives a way out its address: a fixed one has to be free and near.
func (c *Cloud) reach(way M, zone string) *Failure {
	ip := text(way["natIP"])
	if ip == "" {
		way["natIP"] = c.free()
		return nil
	}
	for _, t := range c.things {
		if t.kind == "addresses" && t.f["address"] == ip && strings.HasPrefix(strings.TrimPrefix(zone, "zones/"), strings.TrimPrefix(t.where, "regions/")+"-") {
			if users := c.users(t); len(users) > 0 {
				return &Failure{400, "invalidResourceUsage", "External IP address: " + ip + " is already in-use."}
			}
			return nil
		}
	}
	return invalid("'natIP': '%s'", ip)
}

func (c *Cloud) server(where string, body M) *Failure {
	zone, machine := strings.TrimPrefix(where, "zones/"), last(text(body["machineType"]))
	at := slices.IndexFunc(types, func(t struct {
		name   string
		cpus   int
		mb     int
		shared bool
		arm    bool
		zones  []string
	}) bool {
		return t.name == machine && slices.Contains(t.zones, zone)
	})
	if at < 0 {
		return invalid("'machineType': '%s' does not exist", machine)
	}
	nics := list(body["networkInterfaces"])
	if len(nics) != 1 {
		return invalid("'networkInterfaces'")
	}
	first := fields(nics[0])
	subnet := c.linked(first["subnetwork"])
	if subnet == nil || !strings.HasPrefix(zone, strings.TrimPrefix(subnet.where, "regions/")+"-") {
		return invalid("'subnetwork': '%v'", first["subnetwork"])
	}
	if !c.ready(subnet) {
		return unready(subnet)
	}
	kind := "pd-balanced"
	if strings.HasPrefix(machine, "n4") || strings.HasPrefix(machine, "c4") {
		kind = "hyperdisk-balanced"
	}
	for _, one := range list(body["disks"])[1:] {
		d := c.linked(fields(one)["source"])
		switch {
		case d == nil || d.where != where:
			return invalid("'disks': '%v'", fields(one)["source"])
		case !c.ready(d):
			return unready(d)
		case last(text(d.f["type"])) != kind:
			return invalid("'disks': [%s] features are not compatible with %s", last(text(d.f["type"])), machine)
		case len(c.users(d)) > 0:
			return used(d, c.users(d)[0])
		}
		fields(one)["source"] = d.link()
	}
	boot := fields(list(body["disks"])[0])
	params := fields(boot["initializeParams"])
	if !strings.Contains(text(params["sourceImage"]), "ubuntu-os-cloud") || strings.Contains(text(params["sourceImage"]), "arm64") != types[at].arm || last(text(params["diskType"])) != kind {
		return invalid("'disks[0]': %v", params)
	}
	for _, way := range list(first["accessConfigs"]) {
		if failure := c.reach(fields(way), where); failure != nil {
			return failure
		}
	}
	if c.named("disks", where, text(body["name"])) != nil {
		return &Failure{409, "alreadyExists", "The resource disks/" + text(body["name"]) + " already exists"}
	}
	boot["source"] = c.add("disks", text(body["name"]), where, M{"sourceImage": params["sourceImage"], "sizeGb": params["diskSizeGb"]}).link()
	c.next++
	first["name"], first["network"], first["subnetwork"], first["networkIP"] = "nic0", subnet.f["network"], subnet.link(), fmt.Sprintf("10.0.1.%d", c.next%250+2)
	body["status"] = "RUNNING"
	tags := fields(body["tags"])
	body["tags"] = M{"items": tags["items"], "fingerprint": c.print()}
	return nil
}

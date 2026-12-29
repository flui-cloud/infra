package fakeopenstack

import (
	"net/http"
	"net/netip"
	"slices"
)

func (c *Cloud) network(base string) {
	view := func(t *thing) M { return t.body }
	for kind, name := range map[string]string{"networks": "network", "subnets": "subnet", "ports": "port"} {
		c.pages(base+"/"+kind, kind, view)
		c.one(base+"/"+kind, kind, name, view)
	}
	c.write("POST "+base+"/networks", func(r *http.Request, in M) (int, any) {
		t := c.add("networks", r.PathValue("region"), in["network"].(M)["name"].(string), M{"tags": []string{}})
		return 201, M{"network": t.body}
	})
	c.write("PUT "+base+"/networks/{id}/tags", func(r *http.Request, in M) (int, any) {
		t := c.find("networks", r, "id")
		if t == nil {
			return 404, notFound
		}
		t.body["tags"] = in["tags"]
		c.writes++
		return 200, in
	})
	c.write("POST "+base+"/subnets", func(r *http.Request, in M) (int, any) {
		s := in["subnet"].(M)
		mine := netip.MustParsePrefix(s["cidr"].(string))
		for _, t := range c.things {
			if t.kind == "subnets" && t.body["network_id"] == s["network_id"] && netip.MustParsePrefix(t.body["cidr"].(string)).Overlaps(mine) {
				return refuse(400, "Requested subnet overlaps with another subnet")
			}
		}
		if g, sent := s["gateway_ip"]; !sent || g != nil {
			s["gateway_ip"] = mine.Addr().Next().String()
		}
		return 201, M{"subnet": c.add("subnets", r.PathValue("region"), s["name"].(string), s).body}
	})
	used := func(network any) bool {
		return slices.ContainsFunc(c.things, func(t *thing) bool { return t.kind == "ports" && t.body["network_id"] == network })
	}
	c.write("DELETE "+base+"/subnets/{id}", func(r *http.Request, _ M) (int, any) {
		t := c.find("subnets", r, "id")
		if t == nil {
			return 404, notFound
		}
		// A server takes its address from the last subnet.
		last := t
		for _, o := range c.things {
			if o.kind == "subnets" && o.body["network_id"] == t.body["network_id"] {
				last = o
			}
		}
		if last == t && used(t.body["network_id"]) {
			return refuse(409, "One or more ports have an IP allocation from this subnet.")
		}
		c.drop(t)
		return 204, nil
	})
	c.write("DELETE "+base+"/networks/{id}", func(r *http.Request, _ M) (int, any) {
		t := c.find("networks", r, "id")
		if t == nil {
			return 404, notFound
		}
		if used(t.id) {
			return refuse(409, "There are one or more ports still in use on the network.")
		}
		c.drop(t)
		c.things = slices.DeleteFunc(c.things, func(s *thing) bool { return s.kind == "subnets" && s.body["network_id"] == t.id })
		return 204, nil
	})
}

func (c *Cloud) volumes(base string) {
	view := func(t *thing) M {
		out := M{"id": t.id, "name": t.body["name"], "size": t.body["size"], "metadata": t.body["metadata"], "status": "creating", "attachments": []M{},
			"created_at": t.made.UTC().Format("2006-01-02T15:04:05.000000")}
		if c.ready(t) {
			out["status"] = "available"
			if s := t.body["server"]; s != nil {
				out["status"], out["attachments"] = "in-use", []M{{"server_id": s, "device": "/dev/sdb"}}
			}
		}
		return out
	}
	c.pages(base+"/volumes/detail", "volumes", view)
	c.one(base+"/volumes", "volumes", "volume", view)
	c.write("POST "+base+"/volumes", func(r *http.Request, in M) (int, any) {
		v := in["volume"].(M)
		return 202, M{"volume": view(c.add("volumes", r.PathValue("region"), v["name"].(string), v))}
	})
	c.write("POST "+base+"/volumes/{id}/action", func(r *http.Request, in M) (int, any) {
		t := c.find("volumes", r, "id")
		if t == nil {
			return 404, notFound
		}
		if t.body["server"] != nil && r.Header.Get("OpenStack-API-Version") != "volume 3.42" {
			return refuse(400, "Volume status must be available to extend.")
		}
		t.body["size"] = in["os-extend"].(M)["new_size"]
		return 202, nil
	})
	c.write("DELETE "+base+"/volumes/{id}", func(r *http.Request, _ M) (int, any) {
		t := c.find("volumes", r, "id")
		if t == nil {
			return 404, notFound
		}
		if t.body["server"] != nil || !c.ready(t) {
			return refuse(400, "Volume status must be available or error.")
		}
		c.drop(t)
		return 202, nil
	})
}

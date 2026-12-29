package fakevultr

import (
	"fmt"
	"net/http"
	"slices"
)

type doing = func(r *http.Request, body M) (int, any)

func missing() (int, any) { return 404, "Not found." }

// on runs a change on a thing that has to be there.
func (c *Cloud) on(kind string, do func(t *thing, body M) (int, any)) doing {
	return func(r *http.Request, body M) (int, any) {
		if t := c.find(kind, r.PathValue("id")); t != nil {
			return do(t, body)
		}
		return missing()
	}
}

func (c *Cloud) changing() {
	c.servers()
	c.volumes()
	c.networks()
	c.firewalls()
	c.change("POST /v2/ssh-keys", "create key", func(_ *http.Request, body M) (int, any) {
		return 201, M{"ssh_key": key(c.add("ssh-keys", body))}
	})
	c.change("DELETE /v2/ssh-keys/{id}", "delete key", c.on("ssh-keys", c.goes))
}

func (c *Cloud) goes(t *thing, _ M) (int, any) {
	c.drop(t)
	return 204, nil
}

func (c *Cloud) servers() {
	c.change("POST /v2/instances", "create server", func(_ *http.Request, body M) (int, any) {
		if !slices.ContainsFunc(plans, func(p M) bool {
			where, _ := p["locations"].([]string)
			return p["id"] == body["plan"] && slices.Contains(where, text(body["region"]))
		}) {
			return 400, "Invalid plan for this region"
		}
		joined, _ := body["attach_vpc"].([]any)
		for _, id := range joined {
			if v := c.find("vpcs", text(id)); v == nil || v.f["region"] != body["region"] {
				return 400, "Invalid VPC"
			}
		}
		return 202, M{"instance": c.instance(c.add("instances", body))}
	})
	c.change("PATCH /v2/instances/{id}", "change server", c.on("instances", func(t *thing, body M) (int, any) {
		// What is not a list empties the tags.
		t.f["tags"] = []any{}
		if sent, ok := body["tags"].([]any); ok {
			t.f["tags"] = sent
		}
		if to := text(body["firewall_group_id"]); to == "0" {
			t.f["firewall_group_id"] = ""
		} else if to != "" {
			t.f["firewall_group_id"] = to
		}
		return 202, M{"instance": c.instance(t)}
	}))
	for call, power := range map[string]string{"start": "running", "halt": "stopped", "reboot": "running"} {
		c.change("POST /v2/instances/{id}/"+call, call+" server", c.on("instances", func(t *thing, _ M) (int, any) {
			t.f["power"] = power
			return 204, nil
		}))
	}
	c.change("DELETE /v2/instances/{id}", "delete server", c.on("instances", func(t *thing, _ M) (int, any) {
		for _, b := range c.things {
			if b.kind == "blocks" && b.f["server"] == t.id {
				b.f["server"] = ""
			}
		}
		return c.goes(t, nil)
	}))
}

func (c *Cloud) volumes() {
	c.change("POST /v2/blocks", "create volume", func(_ *http.Request, body M) (int, any) {
		if number(body["size_gb"]) < 10 {
			return 400, "Invalid size"
		}
		if body["block_type"] == "high_perf" && body["region"] != "ams" {
			return 400, "Block type not available in this region"
		}
		return 202, M{"block": c.block(c.add("blocks", body))}
	})
	c.change("POST /v2/blocks/{id}/attach", "attach volume", c.on("blocks", func(t *thing, body M) (int, any) {
		s := c.find("instances", text(body["instance_id"]))
		switch {
		case s == nil || s.f["region"] != t.f["region"]:
			return 400, "Invalid instance"
		case text(t.f["server"]) != "":
			return 400, "Block storage volume is already attached to a server"
		case body["live"] != true:
			return 400, "This would restart the server"
		}
		t.f["server"] = s.id
		return 204, nil
	}))
	c.change("POST /v2/blocks/{id}/detach", "detach volume", c.on("blocks", func(t *thing, _ M) (int, any) {
		if text(t.f["server"]) == "" {
			return 400, "Block storage volume is not currently attached to a server"
		}
		t.f["server"] = ""
		return 204, nil
	}))
	c.change("PATCH /v2/blocks/{id}", "change volume", c.on("blocks", func(t *thing, body M) (int, any) {
		if number(body["size_gb"]) > number(t.f["size_gb"]) {
			t.f["size_gb"] = body["size_gb"]
		}
		return 204, nil
	}))
	c.change("DELETE /v2/blocks/{id}", "delete volume", c.on("blocks", c.goes))
}

func (c *Cloud) networks() {
	c.change("POST /v2/vpcs", "create network", func(_ *http.Request, body M) (int, any) {
		here := 0
		for _, t := range c.things {
			if t.kind == "vpcs" && t.f["region"] == body["region"] {
				here++
			}
		}
		if here >= 5 {
			return 400, "You have reached the maximum number of VPC networks for this location"
		}
		return 201, M{"vpc": c.vpc(c.add("vpcs", body))}
	})
	c.change("DELETE /v2/vpcs/{id}", "delete network", c.on("vpcs", func(t *thing, _ M) (int, any) {
		for _, s := range c.in(t.id) {
			s.f["attach_vpc"] = []any{}
		}
		return c.goes(t, nil)
	}))
}

func (c *Cloud) firewalls() {
	c.change("POST /v2/firewalls", "create firewall", func(_ *http.Request, body M) (int, any) {
		return 201, M{"firewall_group": c.group(c.add("firewalls", body))}
	})
	c.change("DELETE /v2/firewalls/{id}", "delete firewall", c.on("firewalls", func(t *thing, _ M) (int, any) {
		for _, s := range c.things {
			if s.f["firewall_group_id"] == t.id {
				s.f["firewall_group_id"] = ""
			}
		}
		return c.goes(t, nil)
	}))
	c.change("POST /v2/firewalls/{id}/rules", "create rule", c.on("firewalls", func(t *thing, body M) (int, any) {
		same := func(o M) bool {
			for _, k := range []string{"ip_type", "protocol", "port", "subnet", "subnet_size"} {
				if fmt.Sprint(o[k]) != fmt.Sprint(body[k]) {
					return false
				}
			}
			return true
		}
		if body["port"] == nil {
			body["port"] = ""
		}
		if slices.ContainsFunc(t.rules, same) {
			return 400, "This rule is already defined\n"
		}
		if len(t.rules) >= maxRules {
			return 400, fmt.Sprintf("Cannot have more than %d rules per group\n", maxRules)
		}
		c.next++
		body["id"], body["action"], body["source"] = c.next, "accept", fmt.Sprintf("%v/%v", body["subnet"], body["subnet_size"])
		t.rules = append(t.rules, body)
		return 201, M{"firewall_rule": body}
	}))
	c.change("DELETE /v2/firewalls/{id}/rules/{rule}", "delete rule", func(r *http.Request, _ M) (int, any) {
		t := c.find("firewalls", r.PathValue("id"))
		if t == nil {
			return missing()
		}
		t.rules = slices.DeleteFunc(slices.Clone(t.rules), func(o M) bool { return fmt.Sprint(o["id"]) == r.PathValue("rule") })
		return 204, nil
	})
}

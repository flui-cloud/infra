package fakeopenstack

import (
	"net/http"
	"slices"
)

func (c *Cloud) rule(group *thing, body M) M {
	c.next++
	for _, k := range []string{"protocol", "remote_ip_prefix", "remote_group_id", "port_range_min", "port_range_max"} {
		if _, sent := body[k]; !sent {
			body[k] = nil
		}
	}
	body["security_group_id"] = group.id
	rules, _ := group.body["security_group_rules"].([]M)
	group.body["security_group_rules"] = append(rules, body)
	return body
}

func (c *Cloud) groups(base string) {
	c.lists(base, "security-groups", "security_group", func(t *thing) M { return t.body })
	c.write("POST "+base+"/security-groups", func(r *http.Request, in M) (int, any) {
		region, one := r.PathValue("region"), c.keeps(in["security_group"].(M), "security-groups")
		if c.over(region, "security_group") {
			return overQuota("security_group")
		}
		t := c.add("security-groups", region, one["name"].(string), one)
		c.rule(t, M{"direction": "egress", "ethertype": "IPv4"})
		c.rule(t, M{"direction": "egress", "ethertype": "IPv6"})
		return 201, M{"security_group": t.body}
	})
	c.write("POST "+base+"/security-group-rules", func(r *http.Request, in M) (int, any) {
		one := in["security_group_rule"].(M)
		t := c.byID("security-groups", one["security_group_id"])
		if t == nil || !c.shown(t) {
			return missing("Security group", one["security_group_id"])
		}
		if slices.ContainsFunc(t.body["security_group_rules"].([]M), func(o M) bool {
			return o["direction"] == one["direction"] && o["ethertype"] == one["ethertype"] && o["protocol"] == one["protocol"] && o["remote_group_id"] == nil
		}) {
			return deny(409, "SecurityGroupRuleExists", "Security group rule already exists. Rule id is 1.")
		}
		return 201, M{"security_group_rule": c.rule(t, one)}
	})
	c.write("DELETE "+base+"/security-groups/{id}", func(r *http.Request, _ M) (int, any) {
		t := c.find("security-groups", r, "id")
		if t == nil {
			return missing("Security group", r.PathValue("id"))
		}
		if slices.ContainsFunc(c.things, func(p *thing) bool {
			held, _ := p.body["security_groups"].([]any)
			return p.kind == "ports" && slices.Contains(held, any(t.id))
		}) {
			return deny(409, "SecurityGroupInUse", "Security Group %s in use.", t.id)
		}
		c.drop(t)
		return 204, nil
	})
}

// Reachable says whether a server answers the internet on a port: it needs a
// public address, a way to it, and no group that stops the traffic.
func (c *Cloud) Reachable(server string, port int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	o := c.byID("servers", server)
	if o == nil || o.body["status"] != "ACTIVE" || !c.ready(o) {
		return false
	}
	for _, p := range c.things {
		if p.kind != "ports" || p.body["device_id"] != server {
			continue
		}
		outer := c.byID("networks", p.body["network_id"]).body["router:external"] == true
		given := slices.ContainsFunc(c.things, func(f *thing) bool {
			return f.kind == "floatingips" && f.body["port_id"] == p.id && c.wayOut(p, f.body["floating_network_id"]) != nil
		})
		if (outer || given) && c.passes(p, port) {
			return true
		}
	}
	return false
}

func (c *Cloud) passes(p *thing, port int) bool {
	if c.generic.Unguarded || !c.has("security-group") {
		return true
	}
	for _, id := range p.body["security_groups"].([]any) {
		g := c.byID("security-groups", id)
		if g == nil {
			continue
		}
		for _, r := range g.body["security_group_rules"].([]M) {
			low, ranged := r["port_range_min"].(int)
			high, _ := r["port_range_max"].(int)
			if r["direction"] == "ingress" && r["ethertype"] == "IPv4" && r["remote_group_id"] == nil && (!ranged || low <= port && port <= high) {
				return true
			}
		}
	}
	return false
}

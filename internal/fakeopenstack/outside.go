package fakeopenstack

import (
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

var everyExtension = []string{"router", "external-net", "security-group", "port-security", "quotas", "quota_details", "standard-attr-description", "standard-attr-tag", "standard-attr-timestamp", "net-mtu"}

// reads is what the network service tells.
func (c *Cloud) reads(base string) {
	view := func(t *thing) M { return t.body }
	for kind, name := range map[string]string{"networks": "network", "subnets": "subnet", "ports": "port"} {
		c.lists(base, kind, name, view)
	}
	c.read(base+"/extensions", func(*http.Request) (int, any) {
		out := []M{}
		for _, one := range everyExtension {
			if c.has(one) {
				out = append(out, M{"alias": one, "name": one, "links": []any{}})
			}
		}
		return 200, M{"extensions": out}
	})
	c.read(base+"/quotas/"+Project+"/details.json", func(r *http.Request) (int, any) {
		if c.generic.PlainQuotas {
			return missing("Resource", "details")
		}
		return c.quotas(r, true)
	})
	c.read(base+"/quotas/"+Project, func(r *http.Request) (int, any) { return c.quotas(r, false) })
}

// lists answers the list of a kind and one of them. A list of ports can be of
// one owner only.
func (c *Cloud) lists(base, kind, name string, view func(*thing) M) {
	path := strings.ReplaceAll(kind, "_", "-")
	c.one(base+"/"+path, path, name, view)
	c.read(base+"/"+path, func(r *http.Request) (int, any) {
		owner := r.URL.Query().Get("device_id")
		all := slices.DeleteFunc(c.all(path, r.PathValue("region")), func(t *thing) bool { return t.hidden || owner != "" && t.body["device_id"] != owner })
		return c.page(r, strings.ReplaceAll(kind, "-", "_"), all, view)
	})
}

// limited is every kind with a limit, and where the things of it are.
var limited = map[string]string{"network": "networks", "subnet": "subnets", "router": "routers", "floatingip": "floatingips", "security_group": "security-groups", "security_group_rule": "", "port": "ports", "server": "servers"}

func (c *Cloud) used(region, kind string) int {
	n := 0
	for _, t := range c.things {
		if t.kind == limited[kind] && t.region == region && t.body["tenant_id"] != "cloud" {
			n++
		}
	}
	return n
}

func (c *Cloud) quotas(r *http.Request, full bool) (int, any) {
	if c.generic.QuotaStatus != 0 {
		return deny(c.generic.QuotaStatus, "NotAuthorized", "rule:get_quota is disallowed by policy")
	}
	out := M{"vendor": "text"}
	for kind := range limited {
		most, set := c.generic.Quotas[kind]
		if !set {
			most = 50
		}
		out[kind] = any(most)
		if full {
			out[kind] = M{"limit": most, "used": c.used(r.PathValue("region"), kind), "reserved": 0}
		}
	}
	return 200, M{"quota": out}
}

// over says whether one more of a kind is too much.
func (c *Cloud) over(region, kind string) bool {
	most, set := c.generic.Quotas[kind]
	return set && most >= 0 && c.used(region, kind) >= most
}

func overQuota(kind string) (int, any) {
	return deny(409, "OverQuota", "Quota exceeded for resources: ['%s'].", kind)
}

// keeps is what the service writes of what it was sent.
func (c *Cloud) keeps(in M, kind string) M {
	out := M{"tenant_id": Project, "project_id": Project}
	for k, v := range in {
		out[k] = v
	}
	if !c.has("standard-attr-description") && kind != "security-groups" {
		delete(out, "description")
	}
	return out
}

func (c *Cloud) outerNetworks(base string) {
	c.write("POST "+base+"/networks", func(r *http.Request, in M) (int, any) {
		region, n := r.PathValue("region"), c.keeps(in["network"].(M), "networks")
		if c.over(region, "network") {
			return overQuota("network")
		}
		n["router:external"], n["shared"], n["port_security_enabled"] = false, false, !c.generic.Unguarded
		return 201, M{"network": c.add("networks", region, n["name"].(string), n).body}
	})
	c.write("POST "+base+"/subnets", func(r *http.Request, in M) (int, any) {
		s := c.keeps(in["subnet"].(M), "subnets")
		n := c.byID("networks", s["network_id"])
		if n == nil || !c.shown(n) {
			return missing("Network", s["network_id"])
		}
		mine := netip.MustParsePrefix(s["cidr"].(string))
		for _, t := range c.things {
			if t.kind == "subnets" && t.body["network_id"] == n.id && netip.MustParsePrefix(t.body["cidr"].(string)).Overlaps(mine) {
				return deny(400, "InvalidInput", "Invalid input for operation: Requested subnet with cidr: %s for network: %s overlaps with another subnet.", mine, n.id)
			}
		}
		if g, sent := s["gateway_ip"]; !sent || g != nil {
			s["gateway_ip"] = mine.Addr().Next().String()
		}
		t := c.add("subnets", n.region, s["name"].(string), s)
		c.port(n, t, "dhcp-"+t.id, "network:dhcp")
		return 201, M{"subnet": t.body}
	})
	c.write("DELETE "+base+"/subnets/{id}", func(r *http.Request, _ M) (int, any) {
		t := c.find("subnets", r, "id")
		if t == nil {
			return missing("Subnet", r.PathValue("id"))
		}
		if c.busy(func(p *thing) bool { return subnetOf(p) == t.id }) {
			return deny(409, "SubnetInUse", "Unable to complete operation on subnet %s: One or more ports have an IP allocation from this subnet.", t.id)
		}
		c.things = slices.DeleteFunc(c.things, func(p *thing) bool { return p == t || p.kind == "ports" && subnetOf(p) == t.id })
		return 204, nil
	})
	c.write("DELETE "+base+"/networks/{id}", func(r *http.Request, _ M) (int, any) {
		t := c.find("networks", r, "id")
		if t == nil {
			return missing("Network", r.PathValue("id"))
		}
		if c.busy(func(p *thing) bool { return p.body["network_id"] == t.id }) {
			return deny(409, "NetworkInUse", "Unable to complete operation on network %s. There are one or more ports still in use on the network.", t.id)
		}
		c.things = slices.DeleteFunc(c.things, func(o *thing) bool { return o == t || o.body["network_id"] == t.id })
		return 204, nil
	})
	c.write("PUT "+base+"/ports/{id}", func(r *http.Request, in M) (int, any) {
		p := c.find("ports", r, "id")
		if p == nil {
			return missing("Port", r.PathValue("id"))
		}
		if c.generic.Unguarded {
			return deny(409, "PortSecurityPortHasSecurityGroup", "Port has security group associated. Cannot disable port security or IP address until security group is removed.")
		}
		p.body["security_groups"] = in["port"].(M)["security_groups"]
		return 200, M{"port": p.body}
	})
}

// busy leaves out the ports of the service itself, which go with the network.
func (c *Cloud) busy(here func(*thing) bool) bool {
	return slices.ContainsFunc(c.things, func(p *thing) bool {
		return p.kind == "ports" && p.body["device_owner"] != "network:dhcp" && here(p)
	})
}

func subnetOf(p *thing) any { return p.body["fixed_ips"].([]M)[0]["subnet_id"] }

// port takes the next address of a subnet.
func (c *Cloud) port(network, subnet *thing, device, owner string) *thing {
	c.next++
	from := netip.MustParsePrefix(subnet.body["cidr"].(string)).Addr().As4()
	from[3] = byte(2 + c.next%200)
	tenant := Project
	if network.body["tenant_id"] == "cloud" && owner != "compute:"+Zone {
		tenant = "cloud"
	}
	return c.add("ports", network.region, "", M{"device_id": device, "device_owner": owner, "network_id": network.id, "tenant_id": tenant, "security_groups": []any{},
		"port_security_enabled": !c.generic.Unguarded, "fixed_ips": []M{{"subnet_id": subnet.id, "ip_address": netip.AddrFrom4(from).String()}}})
}

func (c *Cloud) subnetsOf(network string) []*thing {
	out := []*thing{}
	for _, t := range c.things {
		if t.kind == "subnets" && t.body["network_id"] == network {
			out = append(out, t)
		}
	}
	return out
}

// Tags are the ones on a thing, for clouds that keep nothing else.
func (c *Cloud) tags(base, kind string) {
	c.write(fmt.Sprintf("PUT %s/%s/{id}/tags", base, kind), func(r *http.Request, in M) (int, any) {
		t := c.find(kind, r, "id")
		if t == nil {
			return missing("Resource", r.PathValue("id"))
		}
		t.body["tags"] = in["tags"]
		return 200, in
	})
}

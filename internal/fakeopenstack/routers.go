package fakeopenstack

import (
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"time"
)

const interfaceOwner = "network:router_interface"

// take uses up one of the public addresses.
func (c *Cloud) take() bool {
	if c.generic.Free == nil {
		return true
	}
	if *c.generic.Free < 1 {
		return false
	}
	*c.generic.Free--
	return true
}

func (c *Cloud) back() {
	if c.generic.Free != nil {
		*c.generic.Free++
	}
}

func (c *Cloud) link(router, subnet *thing) *thing {
	return c.port(c.byID("networks", subnet.body["network_id"]), subnet, router.id, interfaceOwner)
}

// linkOf is the port a router has in a subnet.
func (c *Cloud) linkOf(router string, subnet any) *thing {
	for _, p := range c.things {
		if p.kind == "ports" && p.body["device_id"] == router && subnetOf(p) == subnet {
			return p
		}
	}
	return nil
}

func (c *Cloud) routers(base string) {
	c.lists(base, "routers", "router", func(t *thing) M { return t.body })
	c.write("POST "+base+"/routers", func(r *http.Request, in M) (int, any) {
		region, one := r.PathValue("region"), c.keeps(in["router"].(M), "routers")
		outer := c.byID("networks", one["external_gateway_info"].(M)["network_id"])
		switch {
		case c.over(region, "router"):
			return overQuota("router")
		case outer == nil:
			return missing("Network", "")
		case outer.body["router:external"] != true:
			return deny(400, "BadRequest", "Bad router request: Network %s is not an external network.", outer.id)
		case !c.take():
			return deny(409, "IpAddressGenerationFailure", "No more IP addresses available on network %s.", outer.id)
		}
		return 201, M{"router": c.add("routers", region, one["name"].(string), one).body}
	})
	c.write("DELETE "+base+"/routers/{id}", func(r *http.Request, _ M) (int, any) {
		t := c.find("routers", r, "id")
		if t == nil {
			return missing("Router", r.PathValue("id"))
		}
		if c.busy(func(p *thing) bool { return p.body["device_id"] == t.id }) {
			return deny(409, "RouterInUse", "Router %s still has ports", t.id)
		}
		c.drop(t)
		c.back()
		return 204, nil
	})
	c.write("PUT "+base+"/routers/{id}/add_router_interface", func(r *http.Request, in M) (int, any) {
		t, s := c.find("routers", r, "id"), c.byID("subnets", in["subnet_id"])
		switch {
		case t == nil:
			return missing("Router", r.PathValue("id"))
		case s == nil || !c.shown(s):
			return missing("Subnet", in["subnet_id"])
		case c.linkOf(t.id, s.id) != nil:
			return deny(400, "BadRequest", "Bad router request: Router already has a port on subnet %s.", s.id)
		case s.body["gateway_ip"] == nil:
			return deny(400, "BadRequest", "Bad router request: Subnet for router interface must have a gateway IP.")
		}
		mine := netip.MustParsePrefix(s.body["cidr"].(string))
		for _, o := range c.subnetsOf(t.body["external_gateway_info"].(M)["network_id"].(string)) {
			if netip.MustParsePrefix(o.body["cidr"].(string)).Overlaps(mine) {
				return deny(400, "BadRequest", "Bad router request: Cidr %s of subnet %s overlaps with cidr %s of subnet %s.", mine, s.id, o.body["cidr"], o.id)
			}
		}
		p := c.link(t, s)
		return 200, M{"id": t.id, "subnet_id": s.id, "port_id": p.id}
	})
	c.write("PUT "+base+"/routers/{id}/remove_router_interface", func(r *http.Request, in M) (int, any) {
		t := c.find("routers", r, "id")
		if t == nil {
			return missing("Router", r.PathValue("id"))
		}
		p := c.linkOf(t.id, in["subnet_id"])
		if p == nil {
			return deny(404, "RouterInterfaceNotFoundForSubnet", "Router %s has no interface on subnet %v", t.id, in["subnet_id"])
		}
		for _, f := range c.things {
			if at := c.byID("ports", f.body["port_id"]); f.kind == "floatingips" && at != nil && subnetOf(at) == in["subnet_id"] {
				return deny(409, "RouterInterfaceInUseByFloatingIP", "Router interface for subnet %v on router %s cannot be deleted, as it is required by one or more floating IPs.", in["subnet_id"], t.id)
			}
		}
		c.drop(p)
		return 200, M{"id": t.id, "subnet_id": in["subnet_id"], "port_id": p.id}
	})
}

// wayOut is the router a port is reached through from an external network.
func (c *Cloud) wayOut(port *thing, external any) *thing {
	for _, r := range c.things {
		if r.kind == "routers" && r.body["external_gateway_info"].(M)["network_id"] == external && c.linkOf(r.id, subnetOf(port)) != nil {
			return r
		}
	}
	return nil
}

func (c *Cloud) floating(base string) {
	c.lists(base, "floatingips", "floatingip", func(t *thing) M {
		out := M{}
		if c.has("standard-attr-timestamp") {
			out["created_at"] = t.made.UTC().Format(time.RFC3339)
		}
		for k, v := range t.body {
			if k != "name" {
				out[k] = v
			}
		}
		return out
	})
	c.tags(base, "floatingips")
	c.write("POST "+base+"/floatingips", func(r *http.Request, in M) (int, any) {
		region, one := r.PathValue("region"), c.keeps(in["floatingip"].(M), "floatingips")
		port := c.byID("ports", one["port_id"])
		switch {
		case c.over(region, "floatingip"):
			return overQuota("floatingip")
		case port == nil:
			return missing("Port", one["port_id"])
		case c.wayOut(port, one["floating_network_id"]) == nil:
			return deny(404, "ExternalGatewayForFloatingIPNotFound", "External network %v is not reachable from subnet %v. Therefore, cannot associate Port %s with a Floating IP.", one["floating_network_id"], subnetOf(port), port.id)
		case slices.ContainsFunc(c.things, func(t *thing) bool { return t.kind == "floatingips" && t.body["port_id"] == port.id }):
			return deny(409, "FloatingIPPortAlreadyAssociated", "Cannot associate floating IP with port %s, as that fixed IP already has a floating IP on external network.", port.id)
		case !c.take():
			return deny(400, "ExternalIpAddressExhausted", "Unable to find any IP address on external network %v.", one["floating_network_id"])
		}
		one["router_id"] = c.wayOut(port, one["floating_network_id"]).id
		t := c.add("floatingips", region, "", one)
		one["floating_ip_address"] = fmt.Sprintf("203.0.113.%d", 1+c.next%250)
		return 201, M{"floatingip": t.body}
	})
	c.write("DELETE "+base+"/floatingips/{id}", func(r *http.Request, _ M) (int, any) {
		t := c.find("floatingips", r, "id")
		if t == nil {
			return missing("Floating IP", r.PathValue("id"))
		}
		c.drop(t)
		c.back()
		return 204, nil
	})
}

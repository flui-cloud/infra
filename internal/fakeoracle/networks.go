package fakeoracle

import (
	"maps"
	"net/http"
	"net/netip"
	"slices"
)

// network comes with the routes and the list of what gets in that every new
// one has: that list opens SSH to everybody.
func (c *Cloud) network(region string, body M) *thing {
	f := maps.Clone(body)
	routes := c.add("routetable", region, "AVAILABLE", M{"routeRules": []any{}})
	door := c.add("securitylist", region, "AVAILABLE", M{"ingressSecurityRules": []any{M{"protocol": "6", "source": "0.0.0.0/0", "tcpOptions": M{"destinationPortRange": M{"min": 22, "max": 22}}}}})
	f["defaultRouteTableId"], f["defaultSecurityListId"] = routes.id, door.id
	f["cidrBlock"] = list(f["cidrBlocks"])[0]
	n := c.add("vcn", region, "AVAILABLE", f)
	routes.f["vcnId"], door.f["vcnId"] = n.id, n.id
	return n
}

func (c *Cloud) inside(n *thing, kinds ...string) *thing {
	for _, k := range kinds {
		if in := c.where(k, "vcnId", n.id); len(in) > 0 {
			return in[0]
		}
	}
	return nil
}

// within finds the network something new goes in.
func (c *Cloud) within(region string, body M) (*thing, *Failure) {
	n := c.get("vcn", text(body["vcnId"]))
	switch {
	case body["compartmentId"] != Tenancy || n == nil || n.region != region:
		return nil, hidden()
	case n.state() != "AVAILABLE":
		return nil, busy(n)
	}
	return n, nil
}

func (c *Cloud) networks() {
	c.change("POST vcns", "create network", func(region string, _ *http.Request, body M) (*thing, *Failure) {
		if body["compartmentId"] != Tenancy {
			return nil, hidden()
		}
		for _, one := range list(body["cidrBlocks"]) {
			if p, err := netip.ParsePrefix(text(one)); err != nil || p.Bits() < 16 || p.Bits() > 30 {
				return nil, invalid("The requested CIDR " + text(one) + " is invalid")
			}
		}
		n := c.network(region, body)
		n.turn("PROVISIONING", "AVAILABLE", nil)
		return n, nil
	})
	c.change("DELETE vcns/{id}", "delete network", c.ending("vcn", func(t *thing) *Failure {
		if in := c.inside(t, "subnet", "internetgateway", "networksecuritygroup"); in != nil {
			return used(t, in.kind)
		}
		return nil
	}, func(t *thing) {
		for _, own := range append(c.where("routetable", "vcnId", t.id), c.where("securitylist", "vcnId", t.id)...) {
			c.forget(own)
		}
	}))
	c.change("POST subnets", "create subnet", func(region string, _ *http.Request, body M) (*thing, *Failure) {
		n, refused := c.within(region, body)
		if refused != nil {
			return nil, refused
		}
		p, err := netip.ParsePrefix(text(body["cidrBlock"]))
		if whole, _ := netip.ParsePrefix(text(n.f["cidrBlock"])); err != nil || !whole.Overlaps(p) || p.Bits() < whole.Bits() {
			return nil, invalid("The requested CIDR is not in the VCN")
		}
		for _, o := range c.where("subnet", "vcnId", n.id) {
			if q, _ := netip.ParsePrefix(text(o.f["cidrBlock"])); q.Overlaps(p) {
				return nil, invalid("The requested CIDR " + p.String() + " is invalid: subnet overlaps")
			}
		}
		body["virtualRouterIp"], body["securityListIds"] = p.Addr().Next().String(), []any{n.f["defaultSecurityListId"]}
		t := c.add("subnet", region, "", maps.Clone(body))
		t.turn("PROVISIONING", "AVAILABLE", nil)
		return t, nil
	})
	c.change("DELETE subnets/{id}", "delete subnet", c.ending("subnet", func(t *thing) *Failure {
		if in := c.where("vnic", "subnetId", t.id); len(in) > 0 {
			return used(t, "VNIC "+in[0].id)
		}
		return nil
	}, nil))
	c.change("POST internetGateways", "create gateway", func(region string, _ *http.Request, body M) (*thing, *Failure) {
		n, refused := c.within(region, body)
		if refused != nil {
			return nil, refused
		}
		if in := c.inside(n, "internetgateway"); in != nil {
			return nil, &Failure{400, "LimitExceeded", "A VCN has at most one internet gateway."}
		}
		t := c.add("internetgateway", region, "", maps.Clone(body))
		t.turn("PROVISIONING", "AVAILABLE", nil)
		return t, nil
	})
	c.change("DELETE internetGateways/{id}", "delete gateway", c.ending("internetgateway", func(t *thing) *Failure {
		for _, routes := range c.where("routetable", "vcnId", t.f["vcnId"]) {
			for _, one := range list(routes.f["routeRules"]) {
				if fields(one)["networkEntityId"] == t.id {
					return used(t, "route table "+routes.id)
				}
			}
		}
		return nil
	}, nil))
	c.change("PUT routeTables/{id}", "change routes", c.of("routetable", func(t *thing, _ *http.Request, body M) *Failure {
		for _, one := range list(body["routeRules"]) {
			if c.get("internetgateway", text(fields(one)["networkEntityId"])) == nil {
				return hidden()
			}
		}
		if body["routeRules"] == nil {
			return invalid("Nothing to change")
		}
		t.f["routeRules"] = body["routeRules"]
		return nil
	}))
	c.change("PUT securityLists/{id}", "change door", c.of("securitylist", func(t *thing, _ *http.Request, body M) *Failure {
		maps.Copy(t.f, body)
		return nil
	}))
}

// behind are the network cards a firewall protects.
func (c *Cloud) behind(g *thing) []*thing {
	out := []*thing{}
	for _, t := range c.things {
		if t.kind == "vnic" && slices.Contains(list(t.f["nsgIds"]), any(g.id)) {
			out = append(out, t)
		}
	}
	return out
}

func (c *Cloud) firewalls() {
	c.change("POST networkSecurityGroups", "create firewall", func(region string, _ *http.Request, body M) (*thing, *Failure) {
		if _, refused := c.within(region, body); refused != nil {
			return nil, refused
		}
		t := c.add("networksecuritygroup", region, "", maps.Clone(body))
		t.turn("PROVISIONING", "AVAILABLE", nil)
		return t, nil
	})
	c.change("DELETE networkSecurityGroups/{id}", "delete firewall", c.ending("networksecuritygroup", func(t *thing) *Failure {
		if len(c.behind(t)) > 0 {
			return used(t, "VNIC")
		}
		return nil
	}, func(t *thing) {
		for _, one := range c.where("rule", "group", t.id) {
			c.forget(one)
		}
	}))
	c.change("POST networkSecurityGroups/{id}/actions/addSecurityRules", "add rules", c.of("networksecuritygroup", func(t *thing, _ *http.Request, body M) *Failure {
		all := list(body["securityRules"])
		if refused := c.checked(t, all); refused != nil {
			return refused
		}
		if len(c.where("rule", "group", t.id))+len(all) > 120 {
			return &Failure{400, "LimitExceeded", "The limit of 120 security rules was reached."}
		}
		for _, one := range all {
			made := c.add("rule", t.region, "AVAILABLE", M{"group": t.id, "rule": one})
			fields(one)["id"] = made.id[len(made.id)-6:]
		}
		return nil
	}))
	c.change("POST networkSecurityGroups/{id}/actions/removeSecurityRules", "remove rules", c.of("networksecuritygroup", func(t *thing, _ *http.Request, body M) *Failure {
		return c.each(t, list(body["securityRuleIds"]), func(id any) any { return id }, func(had *thing, _ any) { c.forget(had) })
	}))
	c.change("POST networkSecurityGroups/{id}/actions/updateSecurityRules", "change rules", c.of("networksecuritygroup", func(t *thing, _ *http.Request, body M) *Failure {
		all := list(body["securityRules"])
		if refused := c.checked(t, all); refused != nil {
			return refused
		}
		return c.each(t, all, func(one any) any { return fields(one)["id"] }, func(had *thing, one any) { had.f["rule"] = one })
	}))
	c.change("PUT vnics/{id}", "change card", c.of("vnic", func(t *thing, _ *http.Request, body M) *Failure {
		if refused := c.fitting(text(t.f["subnetId"]), list(body["nsgIds"])); refused != nil {
			return refused
		}
		if body["nsgIds"] != nil {
			t.f["nsgIds"] = body["nsgIds"]
		}
		return nil
	}))
}

func (c *Cloud) each(g *thing, all []any, id func(any) any, do func(had *thing, one any)) *Failure {
	if len(all) == 0 || len(all) > 25 {
		return invalid("Between 1 and 25 rules")
	}
	for _, one := range all {
		at := slices.IndexFunc(c.things, func(t *thing) bool {
			return t.kind == "rule" && t.f["group"] == g.id && fields(t.f["rule"])["id"] == id(one)
		})
		if at < 0 {
			return hidden()
		}
		do(c.things[at], one)
	}
	return nil
}

func (c *Cloud) checked(g *thing, all []any) *Failure {
	if g.state() != "AVAILABLE" {
		return busy(g)
	}
	if len(all) == 0 || len(all) > 25 {
		return invalid("Between 1 and 25 rules")
	}
	for _, one := range all {
		r := fields(one)
		p, err := netip.ParsePrefix(text(r["source"]))
		if err != nil || p != p.Masked() || r["direction"] != "INGRESS" || r["sourceType"] != "CIDR_BLOCK" || len(text(r["description"])) > 255 {
			return invalid("The rule is not valid")
		}
		if n := c.get("vcn", text(g.f["vcnId"])); p.Addr().Is6() && (n == nil || len(list(n.f["ipv6CidrBlocks"])) == 0) {
			return invalid("VCN " + text(g.f["vcnId"]) + " is not applicable for IPv6 security rule CIDR " + p.String() + ".")
		}
		if (r["tcpOptions"] != nil && r["protocol"] != "6") || (r["udpOptions"] != nil && r["protocol"] != "17") || r["protocol"] == "58" != (p.Addr().Is6() && r["protocol"] != "6" && r["protocol"] != "17" && r["protocol"] != "all") {
			return invalid("The protocol does not go with the rest")
		}
		ports := fields(fields(r["tcpOptions"])["destinationPortRange"])
		if r["tcpOptions"] != nil && (number(ports["min"]) < 1 || number(ports["max"]) > 65535) {
			return invalid("The ports are not valid")
		}
	}
	return nil
}

// fitting checks that firewalls are there, few, and in the network of a
// subnet.
func (c *Cloud) fitting(subnet string, walls []any) *Failure {
	s := c.get("subnet", subnet)
	if len(walls) > 5 {
		return &Failure{400, "LimitExceeded", "A VNIC is in at most 5 network security groups."}
	}
	for _, id := range walls {
		if g := c.get("networksecuritygroup", text(id)); g == nil || s == nil || g.f["vcnId"] != s.f["vcnId"] {
			return &Failure{404, "RelatedResourceNotAuthorizedOrNotFound", "Authorization failed or requested resource not found."}
		}
	}
	return nil
}

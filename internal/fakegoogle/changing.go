package fakegoogle

import (
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"slices"
)

type doing = func(where string, r *http.Request, body M) (uint64, *Failure)

func invalid(format string, args ...any) *Failure {
	return &Failure{400, "invalid", "Invalid value for field " + fmt.Sprintf(format, args...)}
}

func used(t *thing, by string) *Failure {
	return &Failure{400, "resourceInUseByAnotherResource", "The " + t.kind + " resource '" + t.name + "' is already being used by '" + by + "'"}
}

func unready(t *thing) *Failure {
	return &Failure{400, "resourceNotReady", "The resource '" + t.link() + "' is not ready"}
}

// on runs a change on a thing that has to be there, and be finished.
func (c *Cloud) on(kind string, do func(t *thing, r *http.Request, body M) *Failure) doing {
	return func(where string, r *http.Request, body M) (uint64, *Failure) {
		t := c.find(kind, where, r.PathValue("name"))
		if t == nil {
			return 0, notFound(where + "/" + kind + "/" + r.PathValue("name"))
		}
		if !c.ready(t) {
			return 0, unready(t)
		}
		return t.id, do(t, r, body)
	}
}

// making adds a thing whose name is free. Its name counts from the moment it
// is asked for, shown or not.
func (c *Cloud) making(kind string, check func(where string, body M) *Failure) doing {
	return func(where string, _ *http.Request, body M) (uint64, *Failure) {
		name := text(body["name"])
		if !aName.MatchString(name) {
			return 0, invalid("'resource.name': '%s'. Must be a match of regex", name)
		}
		if t := c.named(kind, where, name); t != nil {
			return 0, &Failure{409, "alreadyExists", "The resource '" + t.link() + "' already exists"}
		}
		if len(text(body["description"])) > 2048 {
			return 0, invalid("'resource.description': too long")
		}
		if failure := check(where, body); failure != nil {
			return 0, failure
		}
		delete(body, "name")
		return c.add(kind, name, where, maps.Clone(body)).id, nil
	}
}

func (c *Cloud) changing() {
	c.networks()
	c.firewalls()
	c.addresses()
	c.disks()
	c.servers()
}

func (c *Cloud) networks() {
	c.change("POST "+base+"global/networks", "create network", c.making("networks", func(_ string, body M) *Failure {
		if body["autoCreateSubnetworks"] != false {
			return invalid("'autoCreateSubnetworks': legacy networks are not supported")
		}
		return nil
	}))
	c.change("DELETE "+base+"global/networks/{name}", "delete network", c.on("networks", func(t *thing, _ *http.Request, _ M) *Failure {
		for _, o := range c.things {
			if (o.kind == "subnetworks" || o.kind == "firewalls") && text(o.f["network"]) == t.link() {
				return used(t, o.link())
			}
		}
		c.drop(t)
		return nil
	}))
	c.change("POST "+base+"regions/{region}/subnetworks", "create subnet", c.making("subnetworks", func(_ string, body M) *Failure {
		n := c.linked(body["network"])
		if n == nil {
			return invalid("'network': '%v'", body["network"])
		}
		if !c.ready(n) {
			return unready(n)
		}
		p, err := netip.ParsePrefix(text(body["ipCidrRange"]))
		if err != nil {
			return invalid("'ipCidrRange': %v", err)
		}
		for _, o := range c.things {
			if q, err := netip.ParsePrefix(text(o.f["ipCidrRange"])); err == nil && text(o.f["network"]) == n.link() && q.Overlaps(p) {
				return invalid("'ipCidrRange': it overlaps with '%s'", o.link())
			}
		}
		body["network"], body["gatewayAddress"] = n.link(), p.Addr().Next().String()
		return nil
	}))
	c.change("DELETE "+base+"regions/{region}/subnetworks/{name}", "delete subnet", c.on("subnetworks", func(t *thing, _ *http.Request, _ M) *Failure {
		for _, o := range c.things {
			if o.kind == "instances" && text(nic(o)["subnetwork"]) == t.link() {
				return used(t, o.link())
			}
		}
		c.drop(t)
		return nil
	}))
}

func (c *Cloud) firewalls() {
	c.change("POST "+base+"global/firewalls", "create rule", c.making("firewalls", func(_ string, body M) *Failure { return c.rule(body) }))
	c.change("PUT "+base+"global/firewalls/{name}", "change rule", c.on("firewalls", func(t *thing, _ *http.Request, body M) *Failure {
		if body["direction"] != t.f["direction"] {
			return invalid("'direction': it cannot change")
		}
		if refused := c.rule(body); refused != nil {
			return refused
		}
		delete(body, "name")
		t.f = body
		return nil
	}))
	c.change("DELETE "+base+"global/firewalls/{name}", "delete rule", c.on("firewalls", func(t *thing, _ *http.Request, _ M) *Failure { c.drop(t); return nil }))
}

// rule checks one, and keeps it the way it will be read back.
func (c *Cloud) rule(body M) *Failure {
	n := c.linked(body["network"])
	if n == nil {
		return invalid("'network': '%v'", body["network"])
	}
	ranges := append(slices.Clone(list(body["sourceRanges"])), list(body["destinationRanges"])...)
	four := 0
	for _, r := range ranges {
		p, err := netip.ParsePrefix(text(r))
		if err != nil || p != p.Masked() {
			return invalid("'sourceRanges': %v", r)
		}
		if p.Addr().Is4() {
			four++
		}
	}
	if len(ranges) == 0 || four != 0 && four != len(ranges) {
		return invalid("'sourceRanges': must be all IPv4 or all IPv6")
	}
	if (body["direction"] == "EGRESS") == (len(list(body["sourceRanges"])) > 0) {
		return invalid("'direction': it does not go with these ranges")
	}
	if len(list(body["allowed"]))+len(list(body["denied"])) != 1 || len(list(body["targetTags"])) != 1 {
		return invalid("'allowed'")
	}
	for _, one := range list(body["allowed"]) {
		if way := fields(one); way["IPProtocol"] == "58" {
			// Its other name, for who takes the two for different.
			way["IPProtocol"] = "ipv6-icmp"
		}
	}
	slices.Reverse(list(body["sourceRanges"]))
	body["network"] = n.link()
	return nil
}

func (c *Cloud) addresses() {
	c.change("POST "+base+"regions/{region}/addresses", "create address", c.making("addresses", func(_ string, body M) *Failure {
		if body["labels"] != nil {
			return invalid("'labels': they are set on their own")
		}
		body["address"], body["labelFingerprint"] = c.free(), c.print()
		return nil
	}))
	c.change("POST "+base+"regions/{region}/addresses/{name}/setLabels", "label address", c.on("addresses", func(t *thing, _ *http.Request, body M) *Failure {
		if body["labelFingerprint"] != t.f["labelFingerprint"] {
			return &Failure{412, "conditionNotMet", "Labels fingerprint either invalid or resource labels have changed"}
		}
		t.f["labels"], t.f["labelFingerprint"] = body["labels"], c.print()
		return nil
	}))
	c.change("DELETE "+base+"regions/{region}/addresses/{name}", "delete address", c.on("addresses", func(t *thing, _ *http.Request, _ M) *Failure {
		if users := c.users(t); len(users) > 0 {
			return used(t, users[0])
		}
		c.drop(t)
		return nil
	}))
}

// free is an address nobody has had.
func (c *Cloud) free() string {
	c.next++
	return fmt.Sprintf("203.0.%d.%d", 113+c.next/250%100, c.next%250+1)
}

func (c *Cloud) print() string { c.next++; return fmt.Sprintf("print-%d", c.next) }

package fakeazure

import (
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

// put makes something, or changes what already has that name.
func (c *Cloud) put(kind, name string, t *thing, body M, fresh bool) (int, any, *Failure) {
	region := text(body["location"])
	known := slices.ContainsFunc(locations(), func(l M) bool { return l["name"] == region })
	switch {
	case !known:
		return 0, nil, invalid("LocationNotAvailableForResourceType", "The provided location '"+region+"' is not available for resource type '"+written[kind]+"'.")
	case t != nil && fresh:
		return 0, nil, &Failure{412, "PreconditionFailed", "The precondition given in one of the request header(s) evaluated to false."}
	case t != nil && t.then != nil:
		return 0, nil, busy(t)
	case t != nil && t.f["location"] != region:
		return 0, nil, &Failure{409, "InvalidResourceLocation", "The resource '" + name + "' already exists in location '" + text(t.f["location"]) + "'."}
	}
	made := map[string]func(name string, t *thing, body M) *Failure{networks: c.wire, cards: c.plug, addresses: c.lend, walls: c.build, disks: c.disk, servers: c.start}[kind]
	if made == nil {
		return 0, nil, &Failure{404, "InvalidResourceType", "The resource type could not be found."}
	}
	if failure := tagged(body); failure != nil {
		return 0, nil, failure
	}
	if failure := made(name, t, body); failure != nil {
		return 0, nil, failure
	}
	now := c.named(kind, name)
	if t != nil {
		if then := now.then; c.faults.Broken[kind] > 0 {
			c.faults.Broken[kind]--
			now.then = func() {
				then()
				now.p()["provisioningState"] = "Failed"
			}
		}
		return 200, plain(now, false), nil
	}
	if kind == disks {
		return 202, plain(now, false), nil
	}
	return 201, plain(now, false), nil
}

func tagged(body M) *Failure {
	tags := fields(body["tags"])
	for k, v := range tags {
		if len(k) > 512 || len(text(v)) > 256 || strings.ContainsAny(k, `<>%&\?/`) {
			return invalid("InvalidTagNameCharacters", "The tag '"+k+"' is not valid.")
		}
	}
	if len(tags) > 50 {
		return invalid("TooManyTags", "The number of tags is over 50.")
	}
	return nil
}

// keep puts the new fields in, and leaves the ones Azure writes itself.
func (c *Cloud) keep(kind, name string, t *thing, body M, own ...string) *thing {
	if t == nil {
		p := fields(body["properties"])
		for _, k := range append(own, "provisioningState") {
			delete(p, k)
		}
		return c.add(kind, name, body)
	}
	before := t.p()
	for k, v := range body {
		t.f[k] = v
	}
	for _, k := range own {
		if t.p()[k] = before[k]; before[k] == nil {
			delete(t.p(), k)
		}
	}
	return t
}

func (c *Cloud) subnet(n *thing, s M) M {
	fields(s["properties"])["provisioningState"] = "Succeeded"
	s["id"] = text(n.f["id"]) + "/subnets/" + text(s["name"])
	return s
}

func rangeOf(s any) netip.Prefix {
	p, _ := netip.ParsePrefix(text(fields(fields(s)["properties"])["addressPrefix"]))
	return p
}

// parted refuses subnets that are not in the network, or in one another.
func parted(space, subnets []any) *Failure {
	if len(space) == 0 {
		return invalid("InvalidRequestFormat", "The address space is missing.")
	}
	whole, err := netip.ParsePrefix(text(space[0]))
	if err != nil {
		return invalid("InvalidCIDRNotation", "The address prefix is not valid.")
	}
	for i, s := range subnets {
		one := rangeOf(s)
		if !one.IsValid() || !whole.Contains(one.Addr()) || one.Bits() < whole.Bits() {
			return invalid("NetcfgInvalidSubnet", "Subnet '"+text(fields(s)["name"])+"' is not valid in virtual network.")
		}
		for _, other := range subnets[:i] {
			if rangeOf(other).Overlaps(one) {
				return invalid("NetcfgSubnetRangesOverlap", "Subnet '"+text(fields(s)["name"])+"' overlaps with other subnets.")
			}
		}
	}
	return nil
}

func (c *Cloud) wire(name string, t *thing, body M) *Failure {
	p := fields(body["properties"])
	if failure := parted(list(fields(p["addressSpace"])["addressPrefixes"]), list(p["subnets"])); failure != nil {
		return failure
	}
	t = c.keep(networks, name, t, body)
	for _, s := range list(p["subnets"]) {
		c.subnet(t, fields(s))
	}
	t.turn("Updating", nil)
	return nil
}

// ready is something another thing names: it has to be there, in the same
// region and finished.
func (c *Cloud) ready(kind string, ref any, region any) (*thing, *Failure) {
	t := c.linked(kind, ref)
	switch {
	case t == nil:
		return nil, invalid("InvalidResourceReference", "Resource "+text(fields(ref)["id"])+" was not found. Please make sure that the referenced resource exists, and that both resources are in the same region.")
	case t.f["location"] != region:
		return nil, invalid("InvalidResourceReference", "Resource "+text(t.f["id"])+" is in another region.")
	case t.then != nil:
		return nil, &Failure{409, "ReferencedResourceNotProvisioned", "Cannot proceed with operation because resource " + text(t.f["id"]) + " is not in Succeeded state."}
	}
	return t, nil
}

func faceOf(card *thing) M {
	all := list(card.p()["ipConfigurations"])
	if len(all) == 0 {
		return M{}
	}
	return fields(fields(all[0])["properties"])
}

// unplugged takes the address away from a card.
func (c *Cloud) unplugged(card *thing) {
	if a := c.linked(addresses, faceOf(card)["publicIPAddress"]); a != nil {
		delete(a.p(), "ipConfiguration")
	}
}

func (c *Cloud) plug(name string, t *thing, body M) *Failure {
	p := fields(body["properties"])
	all := list(p["ipConfigurations"])
	if len(all) != 1 {
		return invalid("InvalidRequestFormat", "A network interface needs an IP configuration.")
	}
	face, region := fields(fields(all[0])["properties"]), body["location"]
	n, part := c.within(face)
	if n == nil {
		return invalid("InvalidResourceReference", "The subnet was not found.")
	}
	if n.f["location"] != region {
		return invalid("InvalidResourceReference", "The network is in another region.")
	}
	if n.then != nil {
		return &Failure{409, "ReferencedResourceNotProvisioned", "The network is not in Succeeded state."}
	}
	var public *thing
	if face["publicIPAddress"] != nil {
		var failure *Failure
		if public, failure = c.ready(addresses, face["publicIPAddress"], region); failure != nil {
			return failure
		}
		if on := text(fields(public.p()["ipConfiguration"])["id"]); on != "" && !strings.EqualFold(on, link(cards, name)+"/ipConfigurations/main") {
			return invalid("PublicIPAddressInUse", "Resource "+on+" is referencing public IP address "+text(public.f["id"])+" that is already allocated to resource.")
		}
	}
	if p["networkSecurityGroup"] != nil {
		if _, failure := c.ready(walls, p["networkSecurityGroup"], region); failure != nil {
			return failure
		}
	}
	private := ""
	if t != nil {
		private = text(faceOf(t)["privateIPAddress"])
		c.unplugged(t)
	}
	if private == "" {
		c.next++
		private = part.Addr().Next().Next().Next().Next().String()
		private = private[:strings.LastIndexByte(private, '.')+1] + strconv.Itoa(c.next)
	}
	t = c.keep(cards, name, t, body, "virtualMachine")
	face["privateIPAddress"] = private
	fields(all[0])["id"] = text(t.f["id"]) + "/ipConfigurations/" + text(fields(all[0])["name"])
	if public != nil {
		public.p()["ipConfiguration"] = M{"id": fields(all[0])["id"]}
	}
	t.turn("Updating", nil)
	return nil
}

// within is the network and the range a card is in.
func (c *Cloud) within(face M) (*thing, netip.Prefix) {
	id := text(fields(face["subnet"])["id"])
	of, part, _ := strings.Cut(id, "/subnets/")
	if n := c.linked(networks, M{"id": of}); n != nil {
		for _, s := range list(n.p()["subnets"]) {
			if strings.EqualFold(text(fields(s)["name"]), part) {
				return n, rangeOf(s)
			}
		}
	}
	return nil, netip.Prefix{}
}

func (c *Cloud) lend(name string, t *thing, body M) *Failure {
	if fields(body["sku"])["name"] != "Standard" || fields(body["properties"])["publicIPAllocationMethod"] != "Static" {
		return invalid("IPv4BasicSkuPublicIpCountLimitReached", "Cannot create more than 0 IPv4 Basic SKU public IP addresses for this subscription in this region.")
	}
	t = c.keep(addresses, name, t, body, "ipAddress", "ipConfiguration")
	t.turn("Updating", func() {
		if t.p()["ipAddress"] == nil {
			c.next++
			t.p()["ipAddress"] = fmt.Sprintf("20.50.0.%d", c.next)
		}
	})
	return nil
}

func (c *Cloud) build(name string, t *thing, body M) *Failure {
	taken := map[string]bool{}
	for _, one := range list(fields(body["properties"])["securityRules"]) {
		r := fields(fields(one)["properties"])
		way, order := text(r["direction"]), number(r["priority"])
		from, to := text(r["sourceAddressPrefix"]), text(r["destinationAddressPrefix"])
		at := way + strconv.Itoa(order)
		called := "n" + strings.ToLower(text(fields(one)["name"]))
		switch {
		case way != "Inbound" && way != "Outbound", !slices.Contains([]string{"Tcp", "Udp", "Icmp", "*"}, text(r["protocol"])), text(r["access"]) != "Allow" && text(r["access"]) != "Deny":
			return invalid("InvalidRequestFormat", "Cannot parse the request.")
		case order < 100 || order > 4096:
			return invalid("SecurityRuleInvalidPriority", "Security rule has invalid Priority. Value provided: "+strconv.Itoa(order)+" Allowed range 100-4096.")
		case taken[at] || taken[called]:
			return invalid("SecurityRuleConflict", "Security rules have the same Priority and Direction.")
		case !prefixed(from) || !prefixed(to):
			return invalid("SecurityRuleInvalidAddressPrefix", "Security rule has invalid Address prefix.")
		case r["protocol"] == "Icmp" && strings.Contains(from+to, ":"):
			return invalid("SecurityRuleParameterContainsUnsupportedValue", "Security rule parameter Protocol with value Icmp is not supported with IPv6.")
		case !ported(text(r["destinationPortRange"])) || text(r["sourcePortRange"]) != "*":
			return invalid("SecurityRuleInvalidPortRange", "Security rule has invalid Port range.")
		case len(text(r["description"])) > 140:
			return invalid("SecurityRuleInvalidDescription", "The description is over 140 characters.")
		}
		taken[at], taken[called] = true, true
		r["provisioningState"] = "Succeeded"
	}
	c.keep(walls, name, t, body).turn("Updating", nil)
	return nil
}

func prefixed(text string) bool {
	_, err := netip.ParsePrefix(text)
	return text == "*" || err == nil
}

func ported(text string) bool {
	if text == "*" {
		return true
	}
	from, to, found := strings.Cut(text, "-")
	if !found {
		to = from
	}
	a, err := strconv.Atoi(from)
	b, wrong := strconv.Atoi(to)
	return err == nil && wrong == nil && a >= 0 && a <= b && b <= 65535
}

func (c *Cloud) disk(name string, t *thing, body M) *Failure {
	p := fields(body["properties"])
	if number(p["diskSizeGB"]) < 1 || text(fields(p["creationData"])["createOption"]) != "Empty" || text(fields(body["sku"])["name"]) != "StandardSSD_LRS" {
		return invalid("InvalidParameter", "Required parameter 'disk.diskSizeGB' is missing.")
	}
	if t != nil && number(p["diskSizeGB"]) < number(t.p()["diskSizeGB"]) {
		return invalid("OperationNotAllowed", "Reducing disk size is not supported to prevent data loss.")
	}
	t = c.keep(disks, name, t, body, "timeCreated")
	t.p()["timeCreated"] = time.Now().UTC().Format(time.RFC3339Nano)
	t.turn("Creating", nil)
	return nil
}

func (c *Cloud) patch(t *thing, body M) (int, any, *Failure) {
	if failure := tagged(body); failure != nil {
		return 0, nil, failure
	}
	if tags := body["tags"]; tags != nil {
		t.f["tags"] = tags
	}
	if size := number(fields(body["properties"])["diskSizeGB"]); size > 0 && t.kind == disks {
		if size < number(t.p()["diskSizeGB"]) {
			return 0, nil, invalid("OperationNotAllowed", "Reducing disk size is not supported to prevent data loss.")
		}
		t.turn("Updating", func() { t.p()["diskSizeGB"] = float64(size) })
		return 202, plain(t, false), nil
	}
	return 200, plain(t, false), nil
}

// remove refuses what something else still uses.
func (c *Cloud) remove(t *thing) (int, any, *Failure) {
	uses := func(kind string, by func(o *thing) bool) bool {
		return slices.ContainsFunc(c.things, func(o *thing) bool { return o.kind == kind && by(o) })
	}
	switch t.kind {
	case servers:
		c.deaf(t)
		t.turn("Deleting", func() { c.away(t, true) })
		return 202, nil, nil
	case cards:
		if t.p()["virtualMachine"] != nil {
			return 0, nil, invalid("NicInUse", "Network Interface is used by existing resource. In order to delete the network interface, it must be dissociated from the resource.")
		}
	case addresses:
		if t.p()["ipConfiguration"] != nil {
			return 0, nil, invalid("PublicIPAddressCannotBeDeleted", "Public IP address can not be deleted since it is still allocated to resource.")
		}
	case walls:
		if uses(cards, func(o *thing) bool { return c.linked(walls, o.p()["networkSecurityGroup"]) == t }) {
			return 0, nil, invalid("InUseNetworkSecurityGroupCannotBeDeleted", "Network security group cannot be deleted because it is in use by a network interface.")
		}
	case networks:
		if uses(cards, func(o *thing) bool { n, _ := c.within(faceOf(o)); return n == t }) {
			return 0, nil, invalid("InUseSubnetCannotBeDeleted", "Subnet is in use by a network interface and cannot be deleted.")
		}
	case disks:
		if text(t.f["managedBy"]) != "" {
			return 0, nil, &Failure{409, "OperationNotAllowed", "Disk is attached to VM."}
		}
	}
	t.turn("Deleting", func() {
		if t.kind == cards {
			c.unplugged(t)
		}
		c.drop(t)
	})
	return 202, nil, nil
}

// inside is a change to a part of something, or an action on it.
func (c *Cloud) inside(t *thing, method string, path []string, body M) (int, any, *Failure) {
	switch {
	case t.kind == servers && method == http.MethodPost:
		return c.act(t, path[0], body)
	case t.kind != networks || path[0] != "subnets" || len(path) != 2:
		return 0, nil, &Failure{404, "NotFound", "Not found."}
	}
	all := list(t.p()["subnets"])
	at := slices.IndexFunc(all, func(s any) bool { return strings.EqualFold(text(fields(s)["name"]), path[1]) })
	if method == http.MethodDelete {
		if at < 0 {
			return 204, nil, nil
		}
		for _, o := range c.things {
			if n, part := c.within(faceOf(o)); o.kind == cards && n == t && part == rangeOf(all[at]) {
				return 0, nil, invalid("InUseSubnetCannotBeDeleted", "Subnet is in use and cannot be deleted.")
			}
		}
		t.turn("Updating", func() { t.p()["subnets"] = slices.Delete(slices.Clone(all), at, at+1) })
		return 202, nil, nil
	}
	body["name"] = path[1]
	if at >= 0 {
		all = slices.Delete(slices.Clone(all), at, at+1)
	}
	all = append(slices.Clone(all), c.subnet(t, body))
	if failure := parted(list(fields(t.p()["addressSpace"])["addressPrefixes"]), all); failure != nil {
		return 0, nil, failure
	}
	t.p()["subnets"] = all
	fields(body["properties"])["provisioningState"] = "Updating"
	t.turn("Updating", func() { fields(body["properties"])["provisioningState"] = "Succeeded" })
	return 201, body, nil
}

package fakeaws

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (c *Cloud) instanceView(t *thing) string {
	state := c.state(t)
	out := el("instanceId", t.id) + el("instanceType", t.f["type"]) + el("instanceState", el("name", state)) + el("architecture", "x86_64") +
		el("placement", el("availabilityZone", t.f["zone"])) + el("launchTime", date(t.made)) + el("rootDeviceName", "/dev/sda1") + tagSet(t.tags)
	if t.f["why"] != "" {
		out += el("stateReason", el("code", t.f["why"]), el("message", t.f["why"]))
	}
	if state == "terminated" {
		return out
	}
	out += el("vpcId", t.f["vpc-id"]) + el("subnetId", t.f["subnet-id"]) + el("privateIpAddress", t.f["private"])
	groups := ""
	for _, g := range t.groups {
		groups += el("item", el("groupId", g))
	}
	out += el("groupSet", groups)
	owner, ip := "amazon", t.f["public"]
	for _, a := range c.things {
		since, _ := strconv.ParseInt(a.f["since"], 10, 64)
		// The old address is still shown for a moment.
		if a.kind == "elastic-ip" && a.f["joined"] == t.id && time.Since(time.UnixMilli(since)) >= 5*c.faults.Ready {
			owner, ip = Account, a.f["ip"]
		}
	}
	if state == "running" && ip != "" {
		out += el("ipAddress", ip) + el("networkInterfaceSet", el("item", el("association", el("ipOwnerId", owner))))
	}
	disks := el("item", el("deviceName", "/dev/sda1"), el("ebs", el("volumeId", "vol-root")))
	for _, v := range c.things {
		if v.kind == "volume" && v.f["joined"] == t.id {
			disks += el("item", el("deviceName", v.f["device"]), el("ebs", el("volumeId", v.id)))
		}
	}
	return out + el("blockDeviceMapping", disks)
}

func (c *Cloud) volumeView(t *thing) string {
	state, joined := "available", ""
	if !c.ready(t) {
		state = "creating"
	}
	if t.f["joined"] != "" {
		state = "in-use"
		joined = el("item", el("instanceId", t.f["joined"]), el("status", "attached"))
	}
	return el("volumeId", t.id) + el("size", t.f["size"]) + el("availabilityZone", t.f["availability-zone"]) + el("status", state) +
		el("createTime", date(t.made)) + el("attachmentSet", joined) + tagSet(t.tags)
}

func vpcView(t *thing) string {
	return el("vpcId", t.id) + el("state", "available") + el("cidrBlock", t.f["cidr-block"]) + el("isDefault", t.f["is-default"]) + tagSet(t.tags)
}

func subnetView(t *thing) string {
	return el("subnetId", t.id) + el("vpcId", t.f["vpc-id"]) + el("availabilityZone", t.f["availability-zone"]) + el("cidrBlock", t.f["cidr-block"]) + tagSet(t.tags)
}

func gatewayView(t *thing) string {
	joined := ""
	if t.f["joined"] != "" {
		joined = el("item", el("vpcId", t.f["joined"]))
	}
	return el("internetGatewayId", t.id) + el("attachmentSet", joined) + tagSet(t.tags)
}

func addressView(t *thing) string {
	return el("allocationId", t.id) + el("publicIp", t.f["ip"]) + el("instanceId", t.f["joined"]) + tagSet(t.tags)
}

// groupView writes a line as "side|protocol|from|to|range|note".
func groupView(t *thing) string {
	in, out := "", ""
	for _, l := range slices.Sorted(maps.Keys(t.lines)) {
		p := strings.SplitN(l, "|", 6)
		item := el("ipProtocol", p[1])
		if p[1] != "-1" {
			item += el("fromPort", p[2]) + el("toPort", p[3])
		}
		set, name := "ipRanges", "cidrIp"
		if strings.Contains(p[4], ":") {
			set, name = "ipv6Ranges", "cidrIpv6"
		}
		note := ""
		if p[5] != "" {
			note = el("description", text(p[5]))
		}
		item = el("item", item, el(set, el("item", el(name, p[4]), note)))
		if p[0] == "in" {
			in += item
		} else {
			out += item
		}
	}
	return el("groupId", t.id) + el("groupName", text(t.f["group-name"])) + el("vpcId", t.f["vpc-id"]) + el("ipPermissions", in) + el("ipPermissionsEgress", out) + tagSet(t.tags)
}

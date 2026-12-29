package fakeaws

import (
	"encoding/base64"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

var violation = refuse("DependencyViolation", "The resource has a dependent object.")

// token answers a request repeated under the same token with what the first
// one made, whatever became of it.
func (c *Cloud) token(region string, form url.Values) (*thing, *refusal) {
	name := region + form.Get("ClientToken")
	if t := c.tokens[name]; t != nil {
		if c.asked[name] != form.Encode() {
			return nil, refuse("IdempotentParameterMismatch", "The request uses the same client token as a previous request.")
		}
		return t, nil
	}
	return nil, nil
}

func (c *Cloud) keep(region string, form url.Values, t *thing) {
	c.tokens[region+form.Get("ClientToken")], c.asked[region+form.Get("ClientToken")] = t, form.Encode()
}

func (c *Cloud) list(kind, region, set string, form url.Values, view func(*thing) string) (string, *refusal) {
	found, no := c.matching(kind, region, form)
	items := ""
	for _, t := range found {
		items += el("item", view(t))
	}
	return el(set, items), no
}

// authorize changes the lines of a group. Several are taken all or none.
func (c *Cloud) authorize(region, side string, form url.Values, verb byte) (string, *refusal) {
	g, no := c.one("security-group", region, form.Get("GroupId"), "InvalidGroup")
	if no != nil {
		return "", no
	}
	next := maps.Clone(g.lines)
	for i := 1; form.Has("IpPermissions." + strconv.Itoa(i) + ".IpProtocol"); i++ {
		at := "IpPermissions." + strconv.Itoa(i)
		from, to := form.Get(at+".FromPort"), form.Get(at+".ToPort")
		if from == "" {
			from, to = "-1", "-1"
		}
		peer, note := form.Get(at+".IpRanges.1.CidrIp"), form.Get(at+".IpRanges.1.Description")
		if peer == "" {
			peer, note = form.Get(at+".Ipv6Ranges.1.CidrIpv6"), form.Get(at+".Ipv6Ranges.1.Description")
		}
		start := strings.Join([]string{side, form.Get(at + ".IpProtocol"), from, to, peer, ""}, "|")
		there := ""
		for l := range next {
			if strings.HasPrefix(l, start) {
				there = l
			}
		}
		switch {
		case verb == 'A' && there != "":
			return "", refuse("InvalidPermission.Duplicate", "the specified rule already exists")
		case verb == 'A':
			next[start+note] = true
		case there == "":
			return "", refuse("InvalidPermission.NotFound", "The specified rule does not exist in this security group.")
		default:
			delete(next, there)
			if verb == 'U' {
				next[start+note] = true
			}
		}
	}
	g.lines = next
	return el("return", "true"), nil
}

func (c *Cloud) run(region string, form url.Values) (string, *refusal) {
	t, no := c.token(region, form)
	if no != nil {
		return "", no
	}
	if t == nil {
		f := map[string]string{"type": form.Get("InstanceType"), "zone": form.Get("Placement.AvailabilityZone")}
		subnet := form.Get("NetworkInterface.1.SubnetId")
		for _, s := range c.things {
			if s.kind == "subnet" && s.region == region && c.shown(s) && (s.id == subnet || subnet == "" && s.f["default"] != "" && s.f["availability-zone"] == f["zone"]) {
				f["subnet-id"], f["vpc-id"] = s.id, s.f["vpc-id"]
				if s.f["availability-zone"] != f["zone"] {
					return "", refuse("InvalidParameterValue", "The zone and the subnet do not match.")
				}
			}
		}
		for _, o := range c.things {
			young := o.f["default"] == "" && time.Since(o.made) < c.faults.Apart
			if young && o.kind == "subnet" && o.id == subnet {
				f["subnet-id"] = ""
			}
			if young && o.kind == "security-group" && slices.Contains(values(form, "NetworkInterface.1.SecurityGroupId"), o.id) {
				return "", refuse("InvalidGroup.NotFound", "The security group does not exist")
			}
		}
		if f["subnet-id"] == "" {
			return "", refuse("InvalidSubnetID.NotFound", "The subnet ID does not exist")
		}
		if name := form.Get("KeyName"); name != "" && !slices.ContainsFunc(c.things, func(k *thing) bool {
			return k.kind == "key-pair" && k.region == region && c.shown(k) && k.f["key-name"] == name
		}) {
			return "", refuse("InvalidKeyPair.NotFound", "The key pair '"+name+"' does not exist")
		}
		if script, err := base64.StdEncoding.DecodeString(form.Get("UserData")); err != nil || len(script) > 16384 {
			return "", refuse("InvalidParameterValue", "User data is limited to 16384 bytes")
		}
		t = c.add("instance", region, "i", labelled(form), f)
		f["private"], f["public"] = fmt.Sprintf("10.0.1.%d", 10+c.next), fmt.Sprintf("198.51.100.%d", c.next)
		if form.Get("NetworkInterface.1.AssociatePublicIpAddress") != "true" {
			f["public"], f["hidden"] = "", "true"
		}
		t.groups = append(values(form, "NetworkInterface.1.SecurityGroupId"), values(form, "SecurityGroupId")...)
		if len(t.groups) == 0 {
			for _, g := range c.things {
				if g.kind == "security-group" && g.f["vpc-id"] == f["vpc-id"] && g.f["group-name"] == "default" {
					t.groups = []string{g.id}
				}
			}
		}
		if c.faults.NoRoom {
			t.ended, f["why"] = time.Now(), "Server.InsufficientInstanceCapacity"
		}
		c.keep(region, form, t)
	}
	view := strings.Replace(c.instanceView(t), "<name>shutting-down</name>", map[bool]string{true: "<name>pending</name>", false: "<name>shutting-down</name>"}[t.f["why"] != ""], 1)
	return el("instancesSet", el("item", view)), nil
}

func (c *Cloud) ec2(action, region string, form url.Values) (string, *refusal) {
	get := func(kind, parameter, code string) (*thing, *refusal) {
		return c.one(kind, region, form.Get(parameter), code)
	}
	yes := el("return", "true")
	switch action {
	case "DescribeRegions":
		items := ""
		for _, r := range Regions {
			items += el("item", el("regionName", r))
		}
		return el("regionInfo", items), nil
	case "DescribeAvailabilityZones":
		items := ""
		for _, l := range "abc" {
			items += el("item", el("zoneName", region+string(l)), el("zoneState", "available"), el("zoneType", "availability-zone"))
		}
		return el("availabilityZoneInfo", items), nil
	case "DescribeInstances":
		out, no := c.list("instance", region, "x", form, c.instanceView)
		return el("reservationSet", el("item", strings.ReplaceAll(strings.ReplaceAll(out, "<x>", "<instancesSet>"), "</x>", "</instancesSet>"))), no
	case "DescribeVolumes":
		return c.list("volume", region, "volumeSet", form, c.volumeView)
	case "DescribeVpcs":
		return c.list("vpc", region, "vpcSet", form, vpcView)
	case "DescribeSubnets":
		return c.list("subnet", region, "subnetSet", form, subnetView)
	case "DescribeInternetGateways":
		return c.list("internet-gateway", region, "internetGatewaySet", form, gatewayView)
	case "DescribeRouteTables":
		return c.list("route-table", region, "routeTableSet", form, func(t *thing) string { return el("routeTableId", t.id) })
	case "DescribeAddresses":
		return c.list("elastic-ip", region, "addressesSet", form, addressView)
	case "DescribeSecurityGroups":
		return c.list("security-group", region, "securityGroupInfo", form, groupView)
	case "DescribeKeyPairs":
		return c.list("key-pair", region, "keySet", form, func(t *thing) string {
			return el("keyPairId", t.id) + el("keyName", t.f["key-name"]) + el("keyFingerprint", "SHA256:fake") + el("publicKey", t.f["key"]) + el("createTime", date(t.made)) + tagSet(t.tags)
		})
	case "DescribeImages":
		if form.Get("Owner.1") != "099720109477" || !strings.Contains(form.Get("Filter.1.Value.1"), "24.04-amd64") {
			return el("imagesSet"), nil
		}
		items := ""
		for i, day := range []string{"2026-06-01", "2026-12-01", "2026-09-01"} {
			items += el("item", el("imageId", fmt.Sprintf("ami-%d", i)), el("creationDate", day+"T00:00:00.000Z"), el("rootDeviceName", "/dev/sda1"),
				el("blockDeviceMapping", el("item", el("deviceName", "/dev/sda1"), el("ebs", el("volumeSize", 8)))))
		}
		return el("imagesSet", items), nil
	case "DescribeInstanceTypes":
		return c.types(form), nil
	case "DescribeInstanceTypeOfferings":
		items := ""
		for _, o := range []string{"t3.medium a", "t3.medium b", "t3.medium c", "m7i.large b", "trn1.2xlarge a"} {
			name, letter, _ := strings.Cut(o, " ")
			if fits(form, name) {
				items += el("item", el("instanceType", name), el("location", region+letter))
			}
		}
		return el("instanceTypeOfferingSet", items), nil
	case "GetConsoleOutput":
		if _, no := get("instance", "InstanceId", "InvalidInstanceID"); no != nil {
			return "", no
		}
		if form.Get("Latest") == "true" {
			return "", refuse("UnsupportedOperation", "This instance type does not support retrieving the latest console logs.")
		}
		return el("output", base64.StdEncoding.EncodeToString([]byte("one\ntwo\nthree\n"))), nil

	case "ImportKeyPair":
		c.add("key-pair", region, "key", labelled(form), map[string]string{"key-name": form.Get("KeyName"), "key": plain(form.Get("PublicKeyMaterial"))})
		return "", nil
	case "DeleteKeyPair":
		c.things = slices.DeleteFunc(c.things, func(t *thing) bool {
			return t.kind == "key-pair" && t.region == region && t.f["key-name"] == form.Get("KeyName")
		})
		return yes, nil
	case "CreateVpc":
		return el("vpc", vpcView(c.network(region, form.Get("CidrBlock"), labelled(form)))), nil
	case "CreateInternetGateway":
		return el("internetGateway", gatewayView(c.add("internet-gateway", region, "igw", labelled(form), map[string]string{"joined": ""}))), nil
	case "AttachInternetGateway":
		g, no := get("internet-gateway", "InternetGatewayId", "InvalidInternetGatewayID")
		if no != nil {
			return "", no
		}
		if _, no := get("vpc", "VpcId", "InvalidVpcID"); no != nil {
			return "", no
		}
		if g.f["joined"] != "" {
			return "", refuse("Resource.AlreadyAssociated", "already attached")
		}
		g.f["joined"] = form.Get("VpcId")
		return yes, nil
	case "CreateRoute":
		t, no := get("route-table", "RouteTableId", "InvalidRouteTableID")
		if no != nil {
			return "", no
		}
		if t.f["route"] != "" {
			return "", refuse("RouteAlreadyExists", "The route already exists.")
		}
		t.f["route"] = form.Get("GatewayId")
		return yes, nil
	case "CreateSubnet":
		if _, no := get("vpc", "VpcId", "InvalidVpcID"); no != nil {
			return "", no
		}
		for _, s := range c.things {
			if s.kind == "subnet" && s.f["vpc-id"] == form.Get("VpcId") && s.f["cidr-block"] == form.Get("CidrBlock") {
				return "", refuse("InvalidSubnet.Conflict", "The CIDR conflicts with another subnet")
			}
		}
		return el("subnet", subnetView(c.add("subnet", region, "subnet", labelled(form), map[string]string{"vpc-id": form.Get("VpcId"),
			"cidr-block": form.Get("CidrBlock"), "availability-zone": form.Get("AvailabilityZone")}))), nil
	case "CreateSecurityGroup":
		if _, no := get("vpc", "VpcId", "InvalidVpcID"); no != nil {
			return "", no
		}
		if c.holding("security-group", "group-name", form.Get("GroupName")) > 0 {
			return "", refuse("InvalidGroup.Duplicate", "The security group already exists")
		}
		g := c.add("security-group", region, "sg", labelled(form), map[string]string{"vpc-id": form.Get("VpcId"), "group-name": form.Get("GroupName")})
		g.lines = map[string]bool{"out|-1|-1|-1|0.0.0.0/0|": true}
		return el("groupId", g.id), nil
	case "AuthorizeSecurityGroupIngress", "RevokeSecurityGroupIngress", "UpdateSecurityGroupRuleDescriptionsIngress":
		return c.authorize(region, "in", form, action[0])
	case "AuthorizeSecurityGroupEgress", "RevokeSecurityGroupEgress", "UpdateSecurityGroupRuleDescriptionsEgress":
		return c.authorize(region, "out", form, action[0])
	case "AllocateAddress":
		a := c.add("elastic-ip", region, "eipalloc", labelled(form), map[string]string{"joined": ""})
		a.f["ip"] = fmt.Sprintf("203.0.113.%d", c.next)
		return addressView(a), nil
	case "AssociateAddress":
		a, no := get("elastic-ip", "AllocationId", "InvalidAllocationID")
		if no != nil {
			return "", no
		}
		i, no := get("instance", "InstanceId", "InvalidInstanceID")
		if no != nil {
			return "", no
		}
		if a.f["joined"] != "" && a.f["joined"] != i.id && form.Get("AllowReassociation") != "true" {
			return "", refuse("Resource.AlreadyAssociated", "resource "+a.id+" is already associated")
		}
		a.f["joined"], a.f["since"] = i.id, strconv.FormatInt(time.Now().UnixMilli(), 10)
		return yes, nil
	case "CreateTags":
		for _, t := range c.things {
			if t.id == form.Get("ResourceId.1") && t.region == region {
				t.tags[form.Get("Tag.1.Key")] = form.Get("Tag.1.Value")
				return yes, nil
			}
		}
		return "", refuse("InvalidID", "The ID does not exist")
	case "ReleaseAddress":
		a, no := get("elastic-ip", "AllocationId", "InvalidAllocationID")
		if no != nil {
			return "", no
		}
		if c.living("", "") >= 0 && a.f["joined"] != "" && slices.ContainsFunc(c.things, func(t *thing) bool { return t.id == a.f["joined"] && !c.gone(t) }) {
			return "", refuse("InvalidIPAddress.InUse", "Address is in use.")
		}
		c.drop(a)
		return yes, nil
	case "RunInstances":
		return c.run(region, form)
	case "TerminateInstances", "StopInstances", "StartInstances", "RebootInstances":
		t, no := get("instance", "InstanceId.1", "InvalidInstanceID")
		if no != nil {
			return "", no
		}
		switch action {
		case "TerminateInstances":
			if t.ended.IsZero() {
				t.ended = time.Now()
			}
			for _, v := range c.things {
				if v.kind == "volume" && v.f["joined"] == t.id {
					v.f["joined"] = ""
				}
			}
		case "StopInstances":
			t.f["power"] = "stopped"
		case "StartInstances":
			c.next++
			t.f["power"], t.f["public"] = "", fmt.Sprintf("198.51.100.%d", c.next)
			if t.f["hidden"] != "" {
				t.f["public"] = ""
			}
		}
		return "", nil
	case "ModifyInstanceAttribute":
		t, no := get("instance", "InstanceId", "InvalidInstanceID")
		if no != nil {
			return "", no
		}
		t.groups = values(form, "GroupId")
		return yes, nil
	case "CreateVolume":
		t, no := c.token(region, form)
		if no != nil {
			return "", no
		}
		if t == nil {
			t = c.add("volume", region, "vol", labelled(form), map[string]string{"size": form.Get("Size"), "availability-zone": form.Get("AvailabilityZone"), "joined": ""})
			c.keep(region, form, t)
		}
		if !slices.Contains(c.things, t) {
			return strings.Replace(c.volumeView(t), "<status>available", "<status>deleted", 1), nil
		}
		return c.volumeView(t), nil
	case "AttachVolume":
		v, no := get("volume", "VolumeId", "InvalidVolume")
		if no != nil {
			return "", no
		}
		i, no := get("instance", "InstanceId", "InvalidInstanceID")
		if no != nil {
			return "", no
		}
		if v.f["joined"] != "" {
			return "", refuse("VolumeInUse", "already attached")
		}
		if v.f["availability-zone"] != i.f["zone"] {
			return "", refuse("InvalidVolume.ZoneMismatch", "The volume is not in the same availability zone as instance")
		}
		v.f["joined"], v.f["device"] = i.id, form.Get("Device")
		return "", nil
	case "DetachVolume":
		v, no := get("volume", "VolumeId", "InvalidVolume")
		if no != nil {
			return "", no
		}
		v.f["joined"] = ""
		return "", nil
	case "ModifyVolume":
		v, no := get("volume", "VolumeId", "InvalidVolume")
		if no != nil {
			return "", no
		}
		v.f["size"] = form.Get("Size")
		return "", nil
	case "DetachInternetGateway":
		g, no := get("internet-gateway", "InternetGatewayId", "InvalidInternetGatewayID")
		if no != nil {
			return "", no
		}
		if c.living("vpc-id", g.f["joined"]) > 0 {
			return "", violation
		}
		g.f["joined"] = ""
		return yes, nil
	}
	return c.remove(action, region, form)
}

func (c *Cloud) remove(action, region string, form url.Values) (string, *refusal) {
	kinds := map[string][3]string{"DeleteVpc": {"vpc", "VpcId", "InvalidVpcID"}, "DeleteSubnet": {"subnet", "SubnetId", "InvalidSubnetID"},
		"DeleteInternetGateway": {"internet-gateway", "InternetGatewayId", "InvalidInternetGatewayID"},
		"DeleteSecurityGroup":   {"security-group", "GroupId", "InvalidGroup"}, "DeleteVolume": {"volume", "VolumeId", "InvalidVolume"}}
	k, known := kinds[action]
	if !known {
		return "", refuse("InvalidAction", "The action "+action+" is not valid")
	}
	t, no := c.one(k[0], region, form.Get(k[1]), k[2])
	if no != nil {
		return "", no
	}
	used := t.f["joined"] != ""
	switch k[0] {
	case "vpc":
		used = c.holding("subnet", "vpc-id", t.id)+c.holding("internet-gateway", "joined", t.id)+c.holding("security-group", "vpc-id", t.id)+c.living("vpc-id", t.id) > 0
	case "subnet":
		used = c.living("subnet-id", t.id) > 0
	case "security-group":
		used = c.living("group", t.id) > 0
	}
	if used {
		return "", violation
	}
	c.drop(t)
	if k[0] == "vpc" {
		c.things = slices.DeleteFunc(c.things, func(o *thing) bool { return o.f["vpc-id"] == t.id && o.f["default"] != "" })
	}
	return el("return", "true"), nil
}

func fits(form url.Values, name string) bool {
	wanted := values(form, "Filter.1.Value")
	return len(wanted) == 0 || slices.ContainsFunc(wanted, func(w string) bool {
		start, wild := strings.CutSuffix(w, "*")
		return w == name || wild && strings.HasPrefix(name, start)
	})
}

func (c *Cloud) types(form url.Values) string {
	items := ""
	for _, t := range []struct {
		name        string
		vcpu, mib   int
		arch        string
		burst, free bool
	}{{"m7i.large", 2, 8192, "x86_64", false, false}, {"t3.medium", 2, 4096, "x86_64", true, true}, {"trn1.2xlarge", 8, 32768, "x86_64", false, false}} {
		if fits(form, t.name) {
			items += el("item", el("instanceType", t.name), el("vCpuInfo", el("defaultVCpus", t.vcpu)), el("memoryInfo", el("sizeInMiB", t.mib)),
				el("processorInfo", el("supportedArchitectures", el("item", t.arch))), el("burstablePerformanceSupported", t.burst), el("freeTierEligible", t.free))
		}
	}
	return el("instanceTypeSet", items)
}

func plain(encoded string) string {
	raw, _ := base64.StdEncoding.DecodeString(encoded)
	return string(raw)
}

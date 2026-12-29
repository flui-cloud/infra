package aws

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/flui-cloud/infra/protocol"
)

// Tags are the labels of EC2 and IAM.
type Tags []struct {
	Key   string `xml:"key"`
	Value string `xml:"value"`
}

func (t Tags) Map() map[string]string {
	out := make(map[string]string, len(t))
	for _, one := range t {
		out[one.Key] = one.Value
	}
	return out
}

type Region struct {
	Name string `xml:"regionName"`
}

type Zone struct {
	Name  string `xml:"zoneName"`
	State string `xml:"zoneState"`
	Kind  string `xml:"zoneType"`
}

type Instance struct {
	ID       string    `xml:"instanceId"`
	Type     string    `xml:"instanceType"`
	State    string    `xml:"instanceState>name"`
	Reason   string    `xml:"stateReason>message"`
	Zone     string    `xml:"placement>availabilityZone"`
	Arch     string    `xml:"architecture"`
	Public   string    `xml:"ipAddress"`
	Private  string    `xml:"privateIpAddress"`
	Network  string    `xml:"vpcId"`
	Launched time.Time `xml:"launchTime"`
	Tags     Tags      `xml:"tagSet>item"`
	Groups   []struct {
		ID string `xml:"groupId"`
	} `xml:"groupSet>item"`
	Root  string `xml:"rootDeviceName"`
	Disks []struct {
		Device string `xml:"deviceName"`
		Volume string `xml:"ebs>volumeId"`
	} `xml:"blockDeviceMapping>item"`
	// Owners say who holds each public address: AWS, or this account when the
	// address is a fixed one.
	Owners []string `xml:"networkInterfaceSet>item>association>ipOwnerId"`
	IPv6   []string `xml:"networkInterfaceSet>item>ipv6AddressesSet>item>ipv6Address"`
}

type Volume struct {
	ID       string    `xml:"volumeId"`
	Size     int       `xml:"size"`
	Zone     string    `xml:"availabilityZone"`
	State    string    `xml:"status"`
	Created  time.Time `xml:"createTime"`
	Tags     Tags      `xml:"tagSet>item"`
	Attached []struct {
		Instance string `xml:"instanceId"`
		State    string `xml:"status"`
	} `xml:"attachmentSet>item"`
}

type VPC struct {
	ID      string `xml:"vpcId"`
	State   string `xml:"state"`
	Range   string `xml:"cidrBlock"`
	Default bool   `xml:"isDefault"`
	Tags    Tags   `xml:"tagSet>item"`
}

type Subnet struct {
	ID      string `xml:"subnetId"`
	Network string `xml:"vpcId"`
	Zone    string `xml:"availabilityZone"`
	Range   string `xml:"cidrBlock"`
	State   string `xml:"state"`
	Tags    Tags   `xml:"tagSet>item"`
}

type Gateway struct {
	ID       string   `xml:"internetGatewayId"`
	Networks []string `xml:"attachmentSet>item>vpcId"`
	Tags     Tags     `xml:"tagSet>item"`
}

type RouteTable struct {
	ID     string `xml:"routeTableId"`
	Routes []struct {
		To      string `xml:"destinationCidrBlock"`
		Gateway string `xml:"gatewayId"`
	} `xml:"routeSet>item"`
}

type Address struct {
	ID       string `xml:"allocationId"`
	IP       string `xml:"publicIp"`
	Joined   string `xml:"associationId"`
	Instance string `xml:"instanceId"`
	Tags     Tags   `xml:"tagSet>item"`
}

// Permission is one line of a security group.
type Permission struct {
	Protocol string `xml:"ipProtocol"`
	From     *int   `xml:"fromPort"`
	To       *int   `xml:"toPort"`
	IPv4     []struct {
		Range string `xml:"cidrIp"`
		Note  string `xml:"description"`
	} `xml:"ipRanges>item"`
	IPv6 []struct {
		Range string `xml:"cidrIpv6"`
		Note  string `xml:"description"`
	} `xml:"ipv6Ranges>item"`
}

type Group struct {
	ID      string       `xml:"groupId"`
	Name    string       `xml:"groupName"`
	Network string       `xml:"vpcId"`
	In      []Permission `xml:"ipPermissions>item"`
	Out     []Permission `xml:"ipPermissionsEgress>item"`
	Tags    Tags         `xml:"tagSet>item"`
}

type KeyPair struct {
	ID          string    `xml:"keyPairId"`
	Name        string    `xml:"keyName"`
	Fingerprint string    `xml:"keyFingerprint"`
	PublicKey   string    `xml:"publicKey"`
	Created     time.Time `xml:"createTime"`
	Tags        Tags      `xml:"tagSet>item"`
}

type Image struct {
	ID      string `xml:"imageId"`
	Name    string `xml:"name"`
	Created string `xml:"creationDate"`
	Root    string `xml:"rootDeviceName"`
	Disks   []struct {
		Device string `xml:"deviceName"`
		Size   int    `xml:"ebs>volumeSize"`
	} `xml:"blockDeviceMapping>item"`
}

type InstanceType struct {
	Name      string   `xml:"instanceType"`
	VCPU      int      `xml:"vCpuInfo>defaultVCpus"`
	MemoryMiB int      `xml:"memoryInfo>sizeInMiB"`
	Archs     []string `xml:"processorInfo>supportedArchitectures>item"`
	Burstable bool     `xml:"burstablePerformanceSupported"`
	FreeTier  bool     `xml:"freeTierEligible"`
}

type Offering struct {
	Type  string `xml:"instanceType"`
	Place string `xml:"location"`
}

// Filter narrows a list. Several values are alternatives.
type Filter struct {
	Name   string
	Values []string
}

func Where(name string, values ...string) Filter { return Filter{name, values} }

// Tagged are the filters for things carrying every one of these labels.
func Tagged(labels map[string]string) []Filter {
	out := []Filter{}
	for k, v := range labels {
		out = append(out, Where("tag:"+k, v))
	}
	return out
}

// List names the entries of a repeated parameter.
func List(p url.Values, name string, values ...string) {
	for i, v := range values {
		p.Set(name+"."+strconv.Itoa(i+1), v)
	}
}

func with(filters []Filter, more url.Values) url.Values {
	p := url.Values{}
	for k, v := range more {
		p[k] = v
	}
	for i, f := range filters {
		at := "Filter." + strconv.Itoa(i+1)
		p.Set(at+".Name", f.Name)
		List(p, at+".Value", f.Values...)
	}
	return p
}

// EC2Region is EC2 in one region.
type EC2Region struct {
	Client
	Name string
}

// Do asks for a change. A nil out drops the answer.
func (r EC2Region) Do(ctx context.Context, action string, p url.Values, out any) error {
	return r.Query(ctx, EC2(r.Name), action, p, out)
}

// all reads every page of a list. The type P says where in the answer the
// things are.
func all[P any, T any](ctx context.Context, r EC2Region, action string, p url.Values, take func(*P) ([]T, string)) ([]T, error) {
	out := []T{}
	for {
		var page P
		if err := r.Do(ctx, action, p, &page); err != nil {
			return nil, err
		}
		items, next := take(&page)
		out = append(out, items...)
		if next == "" {
			return out, nil
		}
		p.Set("NextToken", next)
	}
}

func (r EC2Region) Regions(ctx context.Context) ([]Region, error) {
	type page struct {
		Items []Region `xml:"regionInfo>item"`
	}
	return all(ctx, r, "DescribeRegions", url.Values{}, func(p *page) ([]Region, string) { return p.Items, "" })
}

func (r EC2Region) Zones(ctx context.Context) ([]Zone, error) {
	type page struct {
		Items []Zone `xml:"availabilityZoneInfo>item"`
	}
	return all(ctx, r, "DescribeAvailabilityZones", url.Values{}, func(p *page) ([]Zone, string) { return p.Items, "" })
}

// Instances leaves out the ones already gone, which EC2 goes on showing for
// about an hour.
func (r EC2Region) Instances(ctx context.Context, filters ...Filter) ([]Instance, error) {
	type page struct {
		Items []Instance `xml:"reservationSet>item>instancesSet>item"`
		Next  string     `xml:"nextToken"`
	}
	filters = append(filters, Where("instance-state-name", "pending", "running", "shutting-down", "stopping", "stopped"))
	return all(ctx, r, "DescribeInstances", with(filters, url.Values{"MaxResults": {"1000"}}), func(p *page) ([]Instance, string) { return p.Items, p.Next })
}

func (r EC2Region) Volumes(ctx context.Context, filters ...Filter) ([]Volume, error) {
	type page struct {
		Items []Volume `xml:"volumeSet>item"`
		Next  string   `xml:"nextToken"`
	}
	return all(ctx, r, "DescribeVolumes", with(filters, url.Values{"MaxResults": {"500"}}), func(p *page) ([]Volume, string) { return p.Items, p.Next })
}

func (r EC2Region) VPCs(ctx context.Context, filters ...Filter) ([]VPC, error) {
	type page struct {
		Items []VPC  `xml:"vpcSet>item"`
		Next  string `xml:"nextToken"`
	}
	return all(ctx, r, "DescribeVpcs", with(filters, nil), func(p *page) ([]VPC, string) { return p.Items, p.Next })
}

func (r EC2Region) Subnets(ctx context.Context, filters ...Filter) ([]Subnet, error) {
	type page struct {
		Items []Subnet `xml:"subnetSet>item"`
		Next  string   `xml:"nextToken"`
	}
	return all(ctx, r, "DescribeSubnets", with(filters, nil), func(p *page) ([]Subnet, string) { return p.Items, p.Next })
}

func (r EC2Region) Gateways(ctx context.Context, filters ...Filter) ([]Gateway, error) {
	type page struct {
		Items []Gateway `xml:"internetGatewaySet>item"`
		Next  string    `xml:"nextToken"`
	}
	return all(ctx, r, "DescribeInternetGateways", with(filters, nil), func(p *page) ([]Gateway, string) { return p.Items, p.Next })
}

func (r EC2Region) RouteTables(ctx context.Context, filters ...Filter) ([]RouteTable, error) {
	type page struct {
		Items []RouteTable `xml:"routeTableSet>item"`
		Next  string       `xml:"nextToken"`
	}
	return all(ctx, r, "DescribeRouteTables", with(filters, nil), func(p *page) ([]RouteTable, string) { return p.Items, p.Next })
}

func (r EC2Region) Addresses(ctx context.Context, filters ...Filter) ([]Address, error) {
	type page struct {
		Items []Address `xml:"addressesSet>item"`
	}
	return all(ctx, r, "DescribeAddresses", with(filters, nil), func(p *page) ([]Address, string) { return p.Items, "" })
}

func (r EC2Region) Groups(ctx context.Context, filters ...Filter) ([]Group, error) {
	type page struct {
		Items []Group `xml:"securityGroupInfo>item"`
		Next  string  `xml:"nextToken"`
	}
	return all(ctx, r, "DescribeSecurityGroups", with(filters, nil), func(p *page) ([]Group, string) { return p.Items, p.Next })
}

func (r EC2Region) KeyPairs(ctx context.Context, filters ...Filter) ([]KeyPair, error) {
	type page struct {
		Items []KeyPair `xml:"keySet>item"`
	}
	return all(ctx, r, "DescribeKeyPairs", with(filters, url.Values{"IncludePublicKey": {"true"}}), func(p *page) ([]KeyPair, string) { return p.Items, "" })
}

func (r EC2Region) Images(ctx context.Context, owner string, filters ...Filter) ([]Image, error) {
	type page struct {
		Items []Image `xml:"imagesSet>item"`
		Next  string  `xml:"nextToken"`
	}
	return all(ctx, r, "DescribeImages", with(filters, url.Values{"Owner.1": {owner}}), func(p *page) ([]Image, string) { return p.Items, p.Next })
}

func (r EC2Region) InstanceTypes(ctx context.Context, filters ...Filter) ([]InstanceType, error) {
	type page struct {
		Items []InstanceType `xml:"instanceTypeSet>item"`
		Next  string         `xml:"nextToken"`
	}
	return all(ctx, r, "DescribeInstanceTypes", with(filters, url.Values{"MaxResults": {"100"}}), func(p *page) ([]InstanceType, string) { return p.Items, p.Next })
}

// Offerings says in which zones machines can be had.
func (r EC2Region) Offerings(ctx context.Context, filters ...Filter) ([]Offering, error) {
	type page struct {
		Items []Offering `xml:"instanceTypeOfferingSet>item"`
		Next  string     `xml:"nextToken"`
	}
	return all(ctx, r, "DescribeInstanceTypeOfferings", with(filters, url.Values{"LocationType": {"availability-zone"}, "MaxResults": {"1000"}}),
		func(p *page) ([]Offering, string) { return p.Items, p.Next })
}

// Only is the one thing with an id, or not_found.
func Only[T any](found []T, err error) (T, error) {
	var none T
	if err != nil {
		return none, err
	}
	if len(found) == 0 {
		return none, protocol.Errorf(protocol.NotFound, "There is nothing with that id at AWS.")
	}
	return found[0], nil
}

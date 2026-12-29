package aws

import (
	"maps"
	"time"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// Tags are the labels of EC2 and IAM.
type Tags map[string]string

func (t Tags) Map() map[string]string { return maps.Clone(t) }

func tags(all []types.Tag) Tags {
	out := Tags{}
	for _, t := range all {
		out[sdk.ToString(t.Key)] = sdk.ToString(t.Value)
	}
	return out
}

type Zone struct{ Name, State, Kind string }

func zone(z types.AvailabilityZone) Zone {
	return Zone{Name: sdk.ToString(z.ZoneName), State: string(z.State), Kind: sdk.ToString(z.ZoneType)}
}

type Disk struct{ Device, Volume string }

type Instance struct {
	ID, Type, State, Zone, Arch, Public, Private, Network, Root string
	// Reason and Cause say why it is in its state, the first to a person.
	Reason, Cause string
	Launched      time.Time
	Tags          Tags
	Groups        []string
	Disks         []Disk
	// Owners say who holds each public address: AWS, or this account when the
	// address is a fixed one.
	Owners []string
	IPv6   []string
}

func instance(i types.Instance) Instance {
	out := Instance{ID: sdk.ToString(i.InstanceId), Type: string(i.InstanceType), Arch: string(i.Architecture), Public: sdk.ToString(i.PublicIpAddress),
		Private: sdk.ToString(i.PrivateIpAddress), Network: sdk.ToString(i.VpcId), Root: sdk.ToString(i.RootDeviceName), Launched: sdk.ToTime(i.LaunchTime), Tags: tags(i.Tags)}
	if i.State != nil {
		out.State = string(i.State.Name)
	}
	if i.StateReason != nil {
		out.Reason, out.Cause = sdk.ToString(i.StateReason.Message), sdk.ToString(i.StateReason.Code)
	}
	if i.Placement != nil {
		out.Zone = sdk.ToString(i.Placement.AvailabilityZone)
	}
	for _, g := range i.SecurityGroups {
		out.Groups = append(out.Groups, sdk.ToString(g.GroupId))
	}
	for _, d := range i.BlockDeviceMappings {
		if d.Ebs != nil {
			out.Disks = append(out.Disks, Disk{Device: sdk.ToString(d.DeviceName), Volume: sdk.ToString(d.Ebs.VolumeId)})
		}
	}
	for _, n := range i.NetworkInterfaces {
		if n.Association != nil {
			out.Owners = append(out.Owners, sdk.ToString(n.Association.IpOwnerId))
		}
		for _, six := range n.Ipv6Addresses {
			out.IPv6 = append(out.IPv6, sdk.ToString(six.Ipv6Address))
		}
	}
	return out
}

type Attachment struct{ Instance, State string }

type Volume struct {
	ID       string
	Size     int
	Zone     string
	State    string
	Created  time.Time
	Tags     Tags
	Attached []Attachment
}

func volume(v types.Volume) Volume {
	out := Volume{ID: sdk.ToString(v.VolumeId), Size: int(sdk.ToInt32(v.Size)), Zone: sdk.ToString(v.AvailabilityZone), State: string(v.State),
		Created: sdk.ToTime(v.CreateTime), Tags: tags(v.Tags)}
	for _, a := range v.Attachments {
		out.Attached = append(out.Attached, Attachment{Instance: sdk.ToString(a.InstanceId), State: string(a.State)})
	}
	return out
}

type VPC struct {
	ID, Range string
	Default   bool
	Tags      Tags
}

func vpc(v types.Vpc) VPC {
	return VPC{ID: sdk.ToString(v.VpcId), Range: sdk.ToString(v.CidrBlock), Default: sdk.ToBool(v.IsDefault), Tags: tags(v.Tags)}
}

type Subnet struct {
	ID, Network, Zone, Range string
	Tags                     Tags
}

func subnet(s types.Subnet) Subnet {
	return Subnet{ID: sdk.ToString(s.SubnetId), Network: sdk.ToString(s.VpcId), Zone: sdk.ToString(s.AvailabilityZone), Range: sdk.ToString(s.CidrBlock), Tags: tags(s.Tags)}
}

type Gateway struct {
	ID       string
	Networks []string
	Tags     Tags
}

func gateway(g types.InternetGateway) Gateway {
	out := Gateway{ID: sdk.ToString(g.InternetGatewayId), Tags: tags(g.Tags)}
	for _, a := range g.Attachments {
		out.Networks = append(out.Networks, sdk.ToString(a.VpcId))
	}
	return out
}

type RouteTable struct{ ID string }

func routeTable(t types.RouteTable) RouteTable { return RouteTable{ID: sdk.ToString(t.RouteTableId)} }

type Address struct {
	ID, IP, Instance string
	Tags             Tags
}

func address(a types.Address) Address {
	return Address{ID: sdk.ToString(a.AllocationId), IP: sdk.ToString(a.PublicIp), Instance: sdk.ToString(a.InstanceId), Tags: tags(a.Tags)}
}

type Range struct{ Peer, Note string }

// Permission is one line of a security group.
type Permission struct {
	Protocol string
	From, To *int32
	Peers    []Range
}

func permissions(all []types.IpPermission) []Permission {
	out := []Permission{}
	for _, p := range all {
		one := Permission{Protocol: sdk.ToString(p.IpProtocol), From: p.FromPort, To: p.ToPort}
		for _, r := range p.IpRanges {
			one.Peers = append(one.Peers, Range{sdk.ToString(r.CidrIp), sdk.ToString(r.Description)})
		}
		for _, r := range p.Ipv6Ranges {
			one.Peers = append(one.Peers, Range{sdk.ToString(r.CidrIpv6), sdk.ToString(r.Description)})
		}
		out = append(out, one)
	}
	return out
}

type Group struct {
	ID, Name, Network string
	In, Out           []Permission
	Tags              Tags
}

func group(g types.SecurityGroup) Group {
	return Group{ID: sdk.ToString(g.GroupId), Name: sdk.ToString(g.GroupName), Network: sdk.ToString(g.VpcId),
		In: permissions(g.IpPermissions), Out: permissions(g.IpPermissionsEgress), Tags: tags(g.Tags)}
}

type KeyPair struct {
	Name, Fingerprint, PublicKey string
	Created                      time.Time
	Tags                         Tags
}

func keyPair(k types.KeyPairInfo) KeyPair {
	return KeyPair{Name: sdk.ToString(k.KeyName), Fingerprint: sdk.ToString(k.KeyFingerprint), PublicKey: sdk.ToString(k.PublicKey), Created: sdk.ToTime(k.CreateTime), Tags: tags(k.Tags)}
}

type Image struct {
	ID, Created, Root string
	// Disk is the size of the disk it starts from.
	Disk int
}

func image(i types.Image) Image {
	out := Image{ID: sdk.ToString(i.ImageId), Created: sdk.ToString(i.CreationDate), Root: sdk.ToString(i.RootDeviceName)}
	for _, d := range i.BlockDeviceMappings {
		if sdk.ToString(d.DeviceName) == out.Root && d.Ebs != nil {
			out.Disk = int(sdk.ToInt32(d.Ebs.VolumeSize))
		}
	}
	return out
}

type InstanceType struct {
	Name                string
	VCPU, MemoryMiB     int
	Archs               []string
	Burstable, FreeTier bool
}

func instanceType(t types.InstanceTypeInfo) InstanceType {
	out := InstanceType{Name: string(t.InstanceType), Burstable: sdk.ToBool(t.BurstablePerformanceSupported), FreeTier: sdk.ToBool(t.FreeTierEligible)}
	if t.VCpuInfo != nil {
		out.VCPU = int(sdk.ToInt32(t.VCpuInfo.DefaultVCpus))
	}
	if t.MemoryInfo != nil {
		out.MemoryMiB = int(sdk.ToInt64(t.MemoryInfo.SizeInMiB))
	}
	if t.ProcessorInfo != nil {
		for _, a := range t.ProcessorInfo.SupportedArchitectures {
			out.Archs = append(out.Archs, string(a))
		}
	}
	return out
}

type Offering struct{ Type, Place string }

func offering(o types.InstanceTypeOffering) Offering {
	return Offering{Type: string(o.InstanceType), Place: sdk.ToString(o.Location)}
}

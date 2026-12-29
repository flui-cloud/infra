package aws

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	// canonical is the account that publishes Ubuntu.
	canonical   = "099720109477"
	addressRole = "public"
	// maxUserData is what EC2 takes, before it is encoded.
	maxUserData = 16384
	defaultDisk = 40
	// letters name a joined volume for AWS. Linux shows it under another name.
	letters = "fghijklmnop"
)

type serverState struct {
	Region string `json:"region"`
	Zone   string `json:"zone,omitempty"`
	Subnet string `json:"subnet,omitempty"`
	Image  string `json:"image,omitempty"`
	Root   string `json:"root,omitempty"`
	Volume int    `json:"volume,omitempty"`
	// Run is drawn anew by every run of the operation.
	Run string `json:"run"`
}

type creation = steps.Op[contract.CreateServerParams, serverState]

var createServer = flow("prepare", map[string]action[contract.CreateServerParams, serverState]{
	"prepare":       prepare,
	"key":           keyForServer,
	"address":       makeAddress,
	"server":        makeServer,
	"running":       waitRunning,
	"join":          joinAddress,
	"volumes":       makeVolume,
	"volume-ready":  waitVolume,
	"volume-attach": attachVolume,
	"result":        result,
})

func prepare(ctx context.Context, a account, op *creation) (steps.Next, error) {
	p, st := &op.Params, &op.State
	switch {
	case p.Name == "":
		return steps.Next{}, protocol.Invalid("name", "The server needs a name.")
	case len(p.SSHKeys) > 1:
		return steps.Next{}, protocol.Invalid("sshKeys", "AWS gives a new server one SSH key.")
	case len(p.Networks) != 1:
		return steps.Next{}, protocol.Invalid("networks", "A server at AWS is in one network.")
	case p.PublicAddress != "" && p.PublicAddress != contract.NoAddress && p.PublicAddress != contract.FixedAddress:
		return steps.Next{}, protocol.Invalid("publicAddress", "A server has no public address, or a fixed one, or the one AWS gives by itself.")
	case len(p.Volumes) > len(letters):
		return steps.Next{}, protocol.Invalid("volumes", "A server can have at most %d volumes.", len(letters))
	}
	if _, err := userData(p); err != nil {
		return steps.Next{}, err
	}
	place := p.Location
	if p.Zone != "" {
		place = p.Zone
	}
	r, zone, err := a.resolve(ctx, "location", place)
	if err != nil {
		return steps.Next{}, err
	}
	st.Region, st.Run = r.Name, rand.Text()
	zones, err := zonesWith(ctx, r, p.Machine, zone)
	if err != nil {
		return steps.Next{}, err
	}
	if st.Subnet, st.Zone, err = pickSubnet(ctx, r, p.Networks[0], zones, zone != "", p.Machine); err != nil {
		return steps.Next{}, err
	}
	if err := chooseImage(ctx, r, op); err != nil {
		return steps.Next{}, err
	}
	return steps.Go("key"), namesFree(ctx, r, op)
}

// zonesWith are the zones of a region that have a machine: the one asked for,
// or all of them.
func zonesWith(ctx context.Context, r aws.EC2Region, machine, zone string) ([]string, error) {
	offered, err := r.Offerings(ctx, aws.Where("instance-type", machine))
	if err != nil {
		return nil, err
	}
	zones := []string{}
	for _, o := range offered {
		zones = append(zones, o.Place)
	}
	slices.Sort(zones)
	switch {
	case len(zones) == 0:
		return nil, protocol.Invalid("machine", "%s is not offered in %s.", machine, r.Name)
	case zone == "":
		return zones, nil
	case !slices.Contains(zones, zone):
		return nil, protocol.Invalid("machine", "%s is not offered in %s. It is in %s.", machine, zone, strings.Join(zones, ", "))
	}
	return []string{zone}, nil
}

func chooseImage(ctx context.Context, r aws.EC2Region, op *creation) error {
	p := &op.Params
	sizes, err := r.InstanceTypes(ctx, aws.Where("instance-type", p.Machine))
	if err != nil {
		return err
	}
	arch := "x86_64"
	if len(sizes) > 0 && slices.Contains(sizes[0].Archs, "arm64") {
		arch = "arm64"
	}
	image, err := findImage(ctx, r, p.Image, arch)
	if err != nil {
		return err
	}
	op.State.Image, op.State.Root = image.ID, image.Root
	if p.DiskGb != 0 && image.Disk > p.DiskGb {
		return protocol.Invalid("diskGb", "The disk needs at least %d GB.", image.Disk)
	}
	return nil
}

// namesFree looks before anything is made, so that a taken name leaves
// nothing to clean up.
func namesFree(ctx context.Context, r aws.EC2Region, op *creation) error {
	if _, err := findOne(ctx, op.Params.Name, mine(op, mainRole), r.Instances, instanceResource(r.Name)); err != nil {
		return err
	}
	for _, v := range op.Params.Volumes {
		if _, err := findOne(ctx, v.Name, mine(op, v.Role), r.Volumes, func(v aws.Volume) *contract.Resource { return volumeResource(v, r.Name) }); err != nil {
			return err
		}
	}
	return nil
}

// pickSubnet takes the part of the network in a zone that has the machine. It
// never chooses between zones by itself: AWS bills what servers of one cluster
// send each other from one zone to another.
func pickSubnet(ctx context.Context, r aws.EC2Region, n contract.ServerNetwork, zones []string, chosen bool, machine string) (subnet, zone string, err error) {
	place, id := module.Split(n.Ref)
	if place != "" && regionOf(place) != r.Name {
		return "", "", protocol.Invalid("networks", "The network is in %s and the server in %s. They have to be in the same region.", place, r.Name)
	}
	all, err := r.Subnets(ctx, inNetwork(id))
	if err != nil {
		return "", "", err
	}
	if n.Subnet != "" {
		all = slices.DeleteFunc(all, func(s aws.Subnet) bool { return s.ID != n.Subnet && s.Range != n.Subnet })
	}
	if len(all) == 0 {
		return "", "", protocol.Invalid("networks", "The network has no subnet to put the server in.")
	}
	slices.SortFunc(all, func(x, y aws.Subnet) int { return strings.Compare(x.Zone+x.ID, y.Zone+y.ID) })
	if !chosen && all[0].Zone != all[len(all)-1].Zone {
		return "", "", protocol.Invalid("zone", "The network covers more than one zone. Say which one the server goes in: AWS bills the traffic between zones.")
	}
	for _, s := range all {
		if slices.Contains(zones, s.Zone) {
			return s.ID, s.Zone, nil
		}
	}
	return "", "", protocol.Invalid("machine", "The network is in %s, and %s can be had in %s.", all[0].Zone, machine, strings.Join(zones, ", "))
}

// findImage is the newest Ubuntu of a version. Every region has its own ids.
func findImage(ctx context.Context, r aws.EC2Region, want contract.Image, arch string) (aws.Image, error) {
	label := "amd64"
	if arch == "arm64" {
		label = arch
	}
	var newest aws.Image
	if want.OS != "ubuntu" {
		return newest, protocol.Invalid("image", "%s is not offered at AWS by this module.", want.OS)
	}
	found, err := r.Images(ctx, canonical, aws.Where("name", "ubuntu/images/hvm-ssd*/ubuntu-*-"+want.Version+"-"+label+"-server-*"), aws.Where("state", "available"))
	if err != nil {
		return newest, err
	}
	for _, i := range found {
		if i.Created > newest.Created {
			newest = i
		}
	}
	if newest.ID == "" {
		return newest, protocol.Invalid("image", "%s %s is not offered in %s.", want.OS, want.Version, r.Name)
	}
	return newest, nil
}

// userData is Flui's script. EC2 takes little, and the system unpacks it by
// itself when it comes compressed.
func userData(p *contract.CreateServerParams) (string, error) {
	if p.Bootstrap == nil || p.Bootstrap.Script == "" {
		return "", nil
	}
	script := p.Bootstrap.Script
	if !strings.HasPrefix(script, "#!") {
		return "", protocol.Invalid("bootstrap", "The first script has to start with #!.")
	}
	if len(script) <= maxUserData {
		return script, nil
	}
	var packed bytes.Buffer
	z, _ := gzip.NewWriterLevel(&packed, gzip.BestCompression)
	_, _ = z.Write([]byte(script))
	_ = z.Close()
	if packed.Len() > maxUserData {
		return "", protocol.Invalid("bootstrap", "The first script is too long for AWS by %d bytes, even compressed.", packed.Len()-maxUserData)
	}
	return packed.String(), nil
}

func keyForServer(ctx context.Context, a account, op *creation) (steps.Next, error) {
	for _, k := range op.Params.SSHKeys {
		l := contract.Labels{contract.LabelManagedBy: contract.ManagedByFlui}
		if _, err := ensureIn(ctx, a.in(op.State.Region), k.Name, k.PublicKey, l); err != nil {
			return steps.Next{}, err
		}
	}
	return steps.Go("address"), nil
}

func addressResource(region string) func(aws.Address) *contract.Resource {
	return func(at aws.Address) *contract.Resource {
		return resource(contract.TypeAddress, at.ID, region, at.Tags, time.Time{})
	}
}

func makeAddress(ctx context.Context, a account, op *creation) (steps.Next, error) {
	if op.Params.PublicAddress != contract.FixedAddress {
		return steps.Go("server"), nil
	}
	r := a.in(op.State.Region)
	_, wait, err := op.Create(ctx, steps.Creation{Type: contract.TypeAddress, Role: addressRole, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			return findOne(ctx, "", mine(op, addressRole), r.Addresses, addressResource(r.Name))
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			made, err := aws.Ask(ctx, r.API.AllocateAddress, &ec2.AllocateAddressInput{Domain: types.DomainTypeVpc,
				TagSpecifications: tagged(types.ResourceTypeElasticIp, op.Params.Name, op.Labels(addressRole, op.Params.Labels), true)})
			if err != nil {
				return nil, err
			}
			return fresh(made.AllocationId, r, op.Params.Name)
		}})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("server"), nil
}

// token is what AWS recognises a repeated request by. AWS may go on
// recognising it after the thing was deleted, so every run draws its own.
func token(op *creation, role string) string {
	return hash(strings.Join([]string{op.Installation, op.Key, role, op.State.Run}, "\n"), 48)
}

func instanceResource(region string) func(aws.Instance) *contract.Resource {
	return func(i aws.Instance) *contract.Resource {
		return resource(contract.TypeServer, i.ID, region, i.Tags, i.Launched)
	}
}

func makeServer(ctx context.Context, a account, op *creation) (steps.Next, error) {
	r := a.in(op.State.Region)
	_, wait, err := op.Create(ctx, steps.Creation{Type: contract.TypeServer, Role: mainRole, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			return findOne(ctx, op.Params.Name, mine(op, mainRole), r.Instances, instanceResource(r.Name))
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			p, err := order(op)
			if err != nil {
				return nil, err
			}
			made, err := aws.Ask(ctx, r.API.RunInstances, p)
			if err != nil || len(made.Instances) == 0 {
				return nil, unsaid(err)
			}
			return fresh(made.Instances[0].InstanceId, r, op.Params.Name)
		}})
	// The key, the firewall and the subnet may be seconds old, and the part of
	// AWS that makes servers may not know them yet.
	if slices.Contains([]string{"InvalidKeyPair.NotFound", "InvalidGroup.NotFound", "InvalidSubnetID.NotFound"}, code(err)) {
		return steps.Wait(pace, 2*time.Minute, "Waiting for AWS to show what the server needs", tooSlow("AWS did not show the key, the firewall or the subnet in time.")), nil
	}
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("running"), nil
}

// order is what AWS is asked for.
func order(op *creation) (*ec2.RunInstancesInput, error) {
	st := &op.State
	script, err := userData(&op.Params)
	if err != nil {
		return nil, err
	}
	disk := op.Params.DiskGb
	if disk == 0 {
		disk = defaultDisk
	}
	groups := []string{}
	for _, f := range op.Params.Firewalls {
		_, id := module.Split(f)
		groups = append(groups, id)
	}
	l := op.Labels(mainRole, op.Params.Labels)
	if op.Params.PublicAddress == contract.NoAddress {
		l[hiddenTag] = "true"
	}
	p := &ec2.RunInstancesInput{ImageId: &st.Image, InstanceType: types.InstanceType(op.Params.Machine), MinCount: new(int32(1)), MaxCount: new(int32(1)),
		ClientToken: new(token(op, mainRole)), Placement: &types.Placement{AvailabilityZone: &st.Zone},
		BlockDeviceMappings: []types.BlockDeviceMapping{{DeviceName: &st.Root,
			Ebs: &types.EbsBlockDevice{VolumeSize: new(int32(disk)), VolumeType: types.VolumeTypeGp3, DeleteOnTermination: new(true)}}},
		// The first script holds secrets and can be read for as long as the
		// server lives. This keeps the containers on it from reading it.
		// Programs of the server itself still can.
		MetadataOptions: &types.InstanceMetadataOptionsRequest{HttpTokens: types.HttpTokensStateRequired, HttpPutResponseHopLimit: new(int32(1))},
		NetworkInterfaces: []types.InstanceNetworkInterfaceSpecification{{DeviceIndex: new(int32(0)), SubnetId: &st.Subnet, Groups: groups,
			AssociatePublicIpAddress: new(op.Params.PublicAddress != contract.NoAddress)}},
		TagSpecifications: tagged(types.ResourceTypeInstance, op.Params.Name, l, false)}
	if script != "" {
		p.UserData = new(base64.StdEncoding.EncodeToString([]byte(script)))
	}
	for _, k := range op.Params.SSHKeys {
		p.KeyName = &k.Name
	}
	return p, nil
}

func instance(ctx context.Context, r aws.EC2Region, id string) (aws.Instance, error) {
	return aws.Only(r.Instances(ctx, aws.Where("instance-id", id)))
}

func theServer(op *creation) *contract.Resource { return op.Resource(contract.TypeServer, mainRole) }

// ended explains a server that went away while it was being made. EC2 accepts
// a server first and says that there is no room, or no right to its disk,
// only afterwards. A server AWS does not show is not one that ended.
func ended(ctx context.Context, r aws.EC2Region, id, region string) error {
	found, err := r.Ended(ctx, aws.Where("instance-id", id))
	if err != nil || len(found) == 0 || found[0].State != "terminated" && found[0].State != "shutting-down" {
		return err
	}
	cause := found[0].Cause
	if strings.Contains(cause, "InsufficientInstanceCapacity") {
		return protocol.Errorf(protocol.Capacity, "AWS has no room for this machine in %s right now.", region).From(cause, "")
	}
	return protocol.Errorf(protocol.InvalidRequest, "AWS ended the server right after it was made.").From(cause, "")
}

func waitRunning(ctx context.Context, a account, op *creation) (steps.Next, error) {
	r, server := a.in(op.State.Region), theServer(op)
	i, err := instance(ctx, r, server.ID)
	if err != nil && !protocol.Is(err, protocol.NotFound) {
		return steps.Next{}, err
	}
	if i.State == "running" {
		return steps.Go("join"), nil
	}
	if err != nil || i.State == "shutting-down" {
		if err := ended(ctx, r, server.ID, op.State.Zone); err != nil {
			return steps.Next{}, err
		}
	}
	return waiting("Waiting for the server to start", "The server did not start in time."), nil
}

func joinAddress(ctx context.Context, a account, op *creation) (steps.Next, error) {
	fixed := op.Resource(contract.TypeAddress, addressRole)
	if fixed == nil {
		return steps.Go("volumes"), nil
	}
	server := theServer(op)
	return early(op, steps.Go("volumes"), give(ctx, a.in(op.State.Region), fixed.ID, server.ID), fixed, server)
}

func result(ctx context.Context, a account, op *creation) (steps.Next, error) {
	r, server := a.in(op.State.Region), theServer(op)
	i, err := instance(ctx, r, server.ID)
	if err != nil {
		return early(op, steps.Next{}, err, server)
	}
	out := toServer(i)
	// The address comes a moment after the server runs, and a fixed one takes
	// the place of another.
	wants := op.Params.PublicAddress
	if wants != contract.NoAddress && out.Addresses.Public4 == "" || wants == contract.FixedAddress && !out.Addresses.Public4Survives {
		return waiting("Waiting for the public address", "The server got no public address."), nil
	}
	out.Volumes = out.Volumes[:0]
	for _, v := range op.Params.Volumes {
		id := op.Resource(contract.TypeVolume, v.Role).ID
		out.Volumes = append(out.Volumes, contract.AttachedVolume{Ref: contract.Ref{ID: id, Location: r.Name}, Role: v.Role, Device: device(id), SizeGb: v.SizeGb})
	}
	return steps.Finish(out), nil
}

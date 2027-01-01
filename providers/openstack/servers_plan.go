package openstack

import (
	"context"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// maxUserData is what the compute service takes: 65535 bytes once encoded.
const maxUserData = 49000

type serverState struct {
	Region string `json:"region"`
	Zone   string `json:"zone,omitempty"`
	Flavor string `json:"flavor,omitempty"`
	Image  string `json:"image,omitempty"`
	// Root is the size of the volume the server starts from, or zero.
	Root int `json:"root,omitempty"`
	// Public is the public network. Through is the private one the public
	// address comes through: without it, the server has a card on Public.
	Public  string `json:"public,omitempty"`
	Through string `json:"through,omitempty"`
	// Networks are the private ones, and Doors the security group of each.
	Networks []string          `json:"networks,omitempty"`
	Doors    map[string]string `json:"doors,omitempty"`
	// Bare is a server on a network where no group can be used.
	Bare bool `json:"bare,omitempty"`
	// Describes says whether an address keeps a description.
	Describes bool `json:"describes,omitempty"`
	Volume    int  `json:"volume,omitempty"`
}

type creation = steps.Op[contract.CreateServerParams, serverState]

func prepare(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	p := &op.Params
	switch {
	case p.Name == "":
		return steps.Next{}, protocol.Invalid("name", "The server needs a name.")
	case len(p.Firewalls) > 0:
		return steps.Next{}, protocol.Invalid("firewalls", "On this cloud Flui uses the firewall on the server, not one of the provider.")
	case len(p.SSHKeys) > 1:
		return steps.Next{}, protocol.Invalid("sshKeys", "This cloud gives a new server one SSH key.")
	case len(p.Networks) == 0:
		return steps.Next{}, protocol.Invalid("networks", "A server on this cloud needs a private network made by Flui.")
	case p.PublicAddress != "":
		return steps.Next{}, protocol.Invalid("publicAddress", "Every server on this cloud gets an ordinary public address.")
	}
	if err := firstScript(p); err != nil {
		return steps.Next{}, err
	}
	for _, choose := range []func(context.Context, *account, *creation) error{chooseRegion, chooseMachine, chooseNetworks} {
		if err := choose(ctx, a, op); err != nil {
			return steps.Next{}, err
		}
	}
	return steps.Go("key"), nil
}

func firstScript(p *contract.CreateServerParams) error {
	if p.Bootstrap == nil {
		return nil
	}
	if s := p.Bootstrap.Script; s != "" && !strings.HasPrefix(s, "#!") {
		return protocol.Invalid("bootstrap", "The first script has to start with #!.")
	}
	if over := len(p.Bootstrap.Script) - maxUserData; over > 0 {
		return protocol.Invalid("bootstrap", "The first script is too long for this cloud by %d bytes.", over)
	}
	return nil
}

// chooseRegion takes the one of the network: a server has to be in the same.
func chooseRegion(_ context.Context, a *account, op *creation) error {
	p, st := &op.Params, &op.State
	var err error
	if st.Region, err = a.resolve(p.Location); err != nil {
		return err
	}
	for _, n := range p.Networks {
		region, id := module.Split(n.Ref)
		if region != "" && region != st.Region {
			return protocol.Invalid("networks", "The network is in %s and the server in %s. They have to be in the same location.", region, st.Region)
		}
		if id == "" {
			return protocol.Invalid("networks", "A server on this cloud needs a private network made by Flui.")
		}
		st.Networks = append(st.Networks, id)
	}
	st.Zone = p.Zone
	return nil
}

func chooseMachine(ctx context.Context, a *account, op *creation) error {
	p, st := &op.Params, &op.State
	var flavors []cloud.Flavor
	var images []cloud.Image
	err := module.Together(ctx,
		module.Into(&flavors, func(ctx context.Context) ([]cloud.Flavor, error) { return a.FlavorsInFull(ctx, st.Region) }),
		module.Into(&images, func(ctx context.Context) ([]cloud.Image, error) { return a.AllImages(ctx, st.Region) }))
	if err != nil {
		return err
	}
	i := slices.IndexFunc(flavors, func(f cloud.Flavor) bool { return f.Name == p.Machine })
	if i < 0 || !offered(flavors[i]) {
		return protocol.Invalid("machine", "%s is not offered in %s.", p.Machine, st.Region)
	}
	f := flavors[i]
	image, err := pickImage(images, p.Image, st.Region)
	if err != nil {
		return err
	}
	if image.MinRAMMegabytes > f.RAM {
		return protocol.Invalid("machine", "%s has too little memory for %s, which needs %d MB.", p.Machine, image.Name, image.MinRAMMegabytes)
	}
	st.Flavor, st.Image, st.Root = f.ID, image.ID, onVolume(f, p.DiskGb, image.MinDiskGigabytes)
	if !a.disks(st.Region) {
		if st.Root > 0 {
			return protocol.Invalid("machine", "%s has a disk of %d GB, which is too small, and %s has no volumes to start from instead.", p.Machine, f.Disk, st.Region)
		}
		if len(p.Volumes) > 0 {
			return protocol.Invalid("volumes", "%s has no volumes.", st.Region)
		}
	}
	// An operation that started over can count what it made already.
	if op.Attempt > 1 {
		return nil
	}
	return a.affords(ctx, st.Region, f, st.Root, p.Volumes)
}

// affords stops before anything is paid for when the project has no room left.
func (a *account) affords(ctx context.Context, region string, f cloud.Flavor, root int, volumes []contract.VolumeToCreate) error {
	l, err := a.Limits(ctx, region)
	if err != nil {
		return optional(err)
	}
	for _, one := range []struct {
		what            string
		used, more, max int
	}{{"servers", l.TotalInstancesUsed, 1, l.MaxTotalInstances}, {"vCPUs", l.TotalCoresUsed, f.VCPUs, l.MaxTotalCores}, {"MB of memory", l.TotalRAMUsed, f.RAM, l.MaxTotalRAMSize}} {
		// Zero is also what a cloud that leaves the limit out reads as.
		if one.max > 0 && one.used+one.more > one.max {
			return beyond(region, one.what, one.used, one.max)
		}
	}
	count, size := len(volumes), root
	if root > 0 {
		count++
	}
	for _, v := range volumes {
		size += v.SizeGb
	}
	if count == 0 {
		return nil
	}
	disks, err := a.StorageLimits(ctx, region)
	if err != nil {
		return optional(err)
	}
	switch {
	case disks.MaxTotalVolumes > 0 && disks.TotalVolumesUsed+count > disks.MaxTotalVolumes:
		return beyond(region, "volumes", disks.TotalVolumesUsed, disks.MaxTotalVolumes)
	case disks.MaxTotalVolumeGigabytes > 0 && disks.TotalGigabytesUsed+size > disks.MaxTotalVolumeGigabytes:
		return beyond(region, "GB of volumes", disks.TotalGigabytesUsed, disks.MaxTotalVolumeGigabytes)
	}
	return nil
}

// optional is for what a cloud may keep to itself. A sign-in that stopped
// working is never that.
func optional(err error) error {
	if protocol.Is(err, protocol.PermissionDenied) || protocol.Is(err, protocol.NotFound) {
		return nil
	}
	return err
}

func beyond(region, what string, used, most int) error {
	e := protocol.Errorf(protocol.Quota, "This project has no room for it in %s: it uses %d of %d %s. Ask whoever runs the cloud for more.", region, used, most, what)
	e.Limit = what
	return e
}

// chooseNetworks reads how each network was made: one with a router of Flui's
// gets a public address pointed at its servers, the others leave the server a
// card on the public network.
func chooseNetworks(ctx context.Context, a *account, op *creation) error {
	st := &op.State
	s, err := a.survey(ctx, st.Region)
	if err != nil {
		return err
	}
	st.Describes, st.Doors = s.has[hasDescriptions], map[string]string{}
	for _, id := range st.Networks {
		if err := chooseNetwork(ctx, a, st, s, id); err != nil {
			return err
		}
	}
	if st.Through != "" {
		if st.Public == "" {
			return protocol.Invalid("networks", "The router of this network leads nowhere any more. Delete the network and make it again.")
		}
		if most := s.quotas["floatingip"].Limit; op.Attempt <= 1 && s.full("floatingip") {
			return beyond(st.Region, "floating IPs", most, most)
		}
		return nil
	}
	n, err := a.public(s)
	if err != nil {
		return err
	}
	if no := s.refusesDirect(n); no != "" {
		return protocol.Invalid("networks", "Servers on this network need a direct public address, which they cannot get: %s. Make a new network.", no)
	}
	st.Public, st.Bare = n.ID, st.Bare || n.Open()
	if open := doors(st.Doors); len(open) > 0 {
		st.Doors[n.ID] = open[0]
	}
	return nil
}

// chooseNetwork notes what the server needs for one of its networks.
func chooseNetwork(ctx context.Context, a *account, st *serverState, s site, id string) error {
	b, err := a.gather(ctx, st.Region, id)
	if err != nil {
		return err
	}
	if b.network == nil {
		return protocol.Invalid("networks", "There is no network with that id in %s.", st.Region)
	}
	if _, l := said(b.network.Name, b.network.Description, b.network.Tags); l[contract.LabelManagedBy] != contract.ManagedByFlui {
		return protocol.Invalid("networks", "%s was not made by Flui. A server on this cloud needs a network made by Flui.", b.network.Name)
	}
	st.Bare = st.Bare || b.network.Open()
	if len(b.groups) > 0 {
		st.Doors[id] = b.groups[0].ID
	} else if err := a.stillOpen(ctx, s); err != nil {
		return err
	}
	if len(b.routers) > 0 && st.Through == "" {
		st.Through, st.Public = id, b.routers[0].GatewayInfo.NetworkID
	}
	return nil
}

// stillOpen is for a network without a group of Flui's.
func (a *account) stillOpen(ctx context.Context, s site) error {
	if !s.has[hasGroups] {
		return nil
	}
	all, err := a.Groups(ctx, s.region)
	if err != nil {
		return err
	}
	return a.openDoor(s.region, all)
}

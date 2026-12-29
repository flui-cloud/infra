package google

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	// publisher is the project that holds the images of Ubuntu.
	publisher = "ubuntu-os-cloud"
	// maxScript is what one value of a server's metadata holds.
	maxScript   = 256 << 10
	defaultDisk = 40
	maxVolumes  = 15
)

type creation = steps.Op[contract.CreateServerParams, state]

var createServer = flow("prepare", map[string]action[contract.CreateServerParams]{
	"prepare": prepare,
	"address": makeAddress,
	"volumes": makeVolume,
	"server":  makeServer,
	"owner":   nameOwner,
	"result":  result,
})

func prepare(ctx context.Context, a account, op *creation) (steps.Next, error) {
	p, st := &op.Params, &op.State
	if err := asked(p); err != nil {
		return steps.Next{}, err
	}
	r, zone, err := a.resolve(ctx, "location", cmp.Or(p.Zone, p.Location))
	if err != nil {
		return steps.Next{}, err
	}
	if st.Region = r.name; p.Location != "" && regionOf(p.Location) != r.name {
		return steps.Next{}, protocol.Invalid("zone", "%s is not in %s.", p.Zone, p.Location)
	}
	n, subnets, err := a.network(ctx, p.Networks[0].Ref)
	if err != nil {
		return steps.Next{}, err
	}
	if st.Subnet, st.Zone, err = pickSubnet(subnets, r.name, zone, p.Networks[0].Subnet); err != nil {
		return steps.Next{}, err
	}
	if err := a.fits(ctx, op); err != nil {
		return steps.Next{}, err
	}
	if _, err := a.tags(ctx, p.Firewalls, n); err != nil {
		return steps.Next{}, err
	}
	return steps.Go("address"), a.namesFree(ctx, op)
}

// asked refuses what can be told wrong without asking Google.
func asked(p *contract.CreateServerParams) error {
	switch {
	case p.Name == "":
		return protocol.Invalid("name", "The server needs a name.")
	case len(p.Networks) != 1:
		return protocol.Invalid("networks", "A server at Google Cloud is in one network.")
	case p.Networks[0].Address != nil:
		return protocol.Invalid("networks", "Google Cloud gives a server its private address by itself.")
	case p.PublicAddress != "" && p.PublicAddress != contract.NoAddress && p.PublicAddress != contract.FixedAddress:
		return protocol.Invalid("publicAddress", "A server has no public address, or a fixed one, or the one Google Cloud gives by itself.")
	case len(p.Volumes) > maxVolumes:
		return protocol.Invalid("volumes", "A server can have at most %d volumes.", maxVolumes)
	case p.Image.OS != "ubuntu":
		return protocol.Invalid("image", "%s is not offered at Google Cloud by this module.", p.Image.OS)
	}
	for _, v := range p.Volumes {
		if v.SizeGb < smallest {
			return protocol.Invalid("volumes", "A volume at Google Cloud has at least %d GB.", smallest)
		}
	}
	if p.Bootstrap == nil || p.Bootstrap.Script == "" {
		return nil
	}
	script := p.Bootstrap.Script
	switch {
	case !strings.HasPrefix(script, "#!"):
		return protocol.Invalid("bootstrap", "The first script has to start with #!.")
	case len(script) > maxScript:
		return protocol.Invalid("bootstrap", "The first script is too long for Google Cloud by %d bytes.", len(script)-maxScript)
	case !utf8.ValidString(script):
		return protocol.Invalid("bootstrap", "The first script has to be text.")
	}
	return nil
}

// pickSubnet takes the part of the network that is tied to a zone. It never
// chooses between zones by itself: Google bills what servers of one cluster
// send each other from one zone to another.
func pickSubnet(all []*compute.Subnetwork, region, zone, wanted string) (subnet, in string, err error) {
	all = slices.DeleteFunc(all, func(s *compute.Subnetwork) bool {
		return last(s.Region) != region || wanted != "" && digits(s.Id) != wanted && s.IpCidrRange != wanted
	})
	if len(all) == 0 {
		return "", "", protocol.Invalid("networks", "The network has no subnet in %s to put the server in.", region)
	}
	zones := []string{}
	for _, s := range all {
		here := ofSubnet(s).labels[placeMark]
		if zone != "" && (here == zone || here == "") {
			return path(s.SelfLink), zone, nil
		}
		zones = append(zones, here)
	}
	slices.Sort(zones)
	zones = slices.Compact(zones)
	switch {
	case zone != "":
		return "", "", protocol.Invalid("zone", "The network is in %s, not in %s. Google Cloud bills the traffic between zones, so the servers of a cluster stay in one.", strings.Join(zones, ", "), zone)
	case len(zones) > 1:
		return "", "", protocol.Invalid("zone", "The network covers more than one zone. Say which one the server goes in: Google Cloud bills the traffic between zones.")
	case zones[0] == "":
		return "", "", protocol.Invalid("zone", "Flui did not make this network, so say in which zone the server goes.")
	}
	return path(all[0].SelfLink), zones[0], nil
}

// fits checks the machine, its image and its disk.
func (a account) fits(ctx context.Context, op *creation) error {
	p, st := &op.Params, &op.State
	m, err := a.MachineTypes.Get(a.project, st.Zone, named(p.Machine, maxName)).Context(ctx).Do()
	if err = said(err); protocol.Is(err, protocol.NotFound) {
		return a.elsewhere(ctx, p.Machine, st.Region, st.Zone)
	}
	if err != nil {
		return err
	}
	image, err := a.image(ctx, p.Image, m.Architecture == "ARM64" || architecture(m.Name) == contract.ARM)
	if err != nil {
		return err
	}
	if p.DiskGb != 0 && int(image.DiskSizeGb) > p.DiskGb {
		return protocol.Invalid("diskGb", "The disk needs at least %d GB.", image.DiskSizeGb)
	}
	st.Image, st.Disk = path(image.SelfLink), diskFor(m.Name)
	return nil
}

// elsewhere says where a machine can be had, when it is not where it was
// asked for.
func (a account) elsewhere(ctx context.Context, machine, region, zone string) error {
	found, err := a.typesIn(ctx, region)
	if err != nil {
		return err
	}
	if zones := found.zones[machine]; len(zones) > 0 {
		return protocol.Invalid("machine", "%s is not offered in %s, where the network is. It is in %s.", machine, zone, strings.Join(zones, ", "))
	}
	return protocol.Invalid("machine", "%s is not offered in %s.", machine, region)
}

// image is the newest Ubuntu of a version.
func (a account) image(ctx context.Context, want contract.Image, arm bool) (*compute.Image, error) {
	name := "ubuntu-" + strings.ReplaceAll(want.Version, ".", "") + "-lts"
	switch {
	case arm:
		name += "-arm64"
	case want.Version != "22.04":
		// From 24.04 on, the name says the kind of processor for both.
		name += "-amd64"
	}
	found, err := a.Images.GetFromFamily(publisher, named(name, maxName)).Context(ctx).Do()
	if err = said(err); protocol.Is(err, protocol.NotFound) {
		return nil, protocol.Invalid("image", "%s %s is not offered at Google Cloud.", want.OS, want.Version)
	}
	return found, err
}

// tags are the ones of the firewalls that stand in front of a server.
func (a account) tags(ctx context.Context, walls []contract.Ref, n *compute.Network) ([]string, error) {
	out := []string{}
	for _, ref := range walls {
		f, err := a.anchor(ctx, ref)
		if protocol.Is(err, protocol.NotFound) {
			return nil, protocol.Invalid("firewalls", "One of the firewalls is not at Google Cloud.")
		}
		if err != nil {
			return nil, err
		}
		if n != nil && path(f.Network) != path(n.SelfLink) {
			return nil, protocol.Invalid("firewalls", "The firewall %s is in another network than the server.", ofWall(f).title)
		}
		out = append(out, f.Name)
	}
	return out, nil
}

// namesFree looks before anything is made, so that a taken name leaves
// nothing to clean up.
func (a account) namesFree(ctx context.Context, op *creation) error {
	if _, err := a.theServer(op).find(ctx, mine(op, mainRole)); err != nil {
		return err
	}
	// The first disk of a server takes its name. When a server of that name has
	// it, it is the one a try cut short made.
	name := named(op.Params.Name, maxName)
	d, err := a.Disks.Get(a.project, op.State.Zone, name).Context(ctx).Do()
	if err = said(err); err != nil && !protocol.Is(err, protocol.NotFound) {
		return err
	}
	if err == nil && !slices.ContainsFunc(d.Users, func(u string) bool { return last(u) == name }) {
		return protocol.Errorf(protocol.Conflict, "A disk named %q is already there at Google Cloud, and the first disk of the server needs that name.", name)
	}
	for _, v := range op.Params.Volumes {
		if named(v.Name, maxName) == name {
			return protocol.Invalid("volumes", "At Google Cloud a volume cannot have the name of its server.")
		}
		if _, err := described(v.Name, op.Labels(v.Role, v.Labels)); err != nil {
			return err
		}
		if _, err := a.theVolume(op, v).find(ctx, mine(op, v.Role)); err != nil {
			return err
		}
	}
	_, err = described(op.Params.Name, op.Labels(mainRole, op.Params.Labels))
	return err
}

package oracle

import (
	"cmp"
	"context"
	"encoding/base64"
	"regexp"
	"slices"
	"strings"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	initialUser = "ubuntu"
	// smallest is what a disk at Oracle has at least, the first one too.
	smallest   = 50
	maxVolumes = 15
	// maxScript is Flui's part of the 32,000 bytes a server's metadata holds:
	// packed, it still grows by a third to travel as text.
	maxScript   = 21000
	maxMetadata = 32000
)

// opening goes before Flui's own script. Oracle's Ubuntu lets in only SSH and
// lets nothing through, whatever the firewall outside says. The rest of its
// rules stay: a server needs them to reach its first disk.
const opening = `if [ -f /etc/iptables/rules.v4 ]; then
  sed -i -E '/^-A (INPUT|FORWARD) -j REJECT/d' /etc/iptables/rules.v4
  iptables-restore < /etc/iptables/rules.v4
fi
`

// aShell is the first line of a script the opening can go into.
var aShell = regexp.MustCompile(`^#!\s*(/usr)?/bin/(env (-S )?)?(ba|da)?sh( [^\n]*)?\n`)

type creation = steps.Op[contract.CreateServerParams, state]

var createServer = creating("prepare", map[string]action[contract.CreateServerParams]{
	"prepare": prepare,
	"server":  makeServer,
	"address": makeAddress,
	"running": started,
	"volumes": makeVolume,
	"attach":  attachVolume,
	"result":  result,
})

func prepare(ctx context.Context, a account, op *creation) (steps.Next, error) {
	p, st := &op.Params, &op.State
	if err := asked(p); err != nil {
		return steps.Next{}, err
	}
	r, has, zone, err := a.resolve(ctx, "location", cmp.Or(p.Zone, p.Location))
	if err != nil {
		return steps.Next{}, err
	}
	if st.Region = r.name; p.Location != "" && regionOf(p.Location) != r.name {
		return steps.Next{}, protocol.Invalid("zone", "%s is not in %s.", p.Zone, p.Location)
	}
	zones, err := r.offering(ctx, a, has, p.Machine)
	if err != nil {
		return steps.Next{}, err
	}
	if err := r.placed(ctx, a, op, zone, zones); err != nil {
		return steps.Next{}, err
	}
	m, _ := sized(p.Machine)
	images, err := r.images(ctx, p.Image.Version, m.shape)
	if err != nil {
		return steps.Next{}, err
	}
	images = slices.DeleteFunc(images, func(i core.Image) bool { return strings.Contains(value(i.DisplayName), "Minimal") })
	if len(images) == 0 {
		return steps.Next{}, protocol.Invalid("image", "%s %s is not offered for this machine in %s.", p.Image.OS, p.Image.Version, r.name)
	}
	st.Image = value(images[0].Id)
	return steps.Go("server"), r.namesFree(ctx, op)
}

// asked refuses what can be told wrong without asking Oracle.
func asked(p *contract.CreateServerParams) error {
	switch {
	case p.Name == "":
		return protocol.Invalid("name", "The server needs a name.")
	case len(p.Networks) != 1:
		return protocol.Invalid("networks", "A server at Oracle Cloud is in one network.")
	case p.Networks[0].Address != nil:
		return protocol.Invalid("networks", "This module lets Oracle Cloud choose the private address of a server.")
	case p.PublicAddress != "" && p.PublicAddress != contract.NoAddress && p.PublicAddress != contract.FixedAddress:
		return protocol.Invalid("publicAddress", "A server has no public address, or a fixed one, or the one Oracle Cloud gives by itself.")
	case len(p.Volumes) > maxVolumes:
		return protocol.Invalid("volumes", "A server can have at most %d volumes.", maxVolumes)
	case len(p.Firewalls) > maxWalls:
		return protocol.Invalid("firewalls", "A server at Oracle Cloud can be behind %d firewalls.", maxWalls)
	case p.Image.OS != "ubuntu":
		return protocol.Invalid("image", "%s is not offered at Oracle Cloud by this module.", p.Image.OS)
	case p.DiskGb != 0 && p.DiskGb < smallest:
		return protocol.Invalid("diskGb", "A disk at Oracle Cloud has at least %d GB.", smallest)
	}
	for _, v := range p.Volumes {
		if v.SizeGb < smallest {
			return protocol.Invalid("volumes", "A volume at Oracle Cloud has at least %d GB.", smallest)
		}
	}
	_, err := metadata(p)
	return err
}

// metadata is what a server reads about itself when it starts.
func metadata(p *contract.CreateServerParams) (map[string]string, error) {
	script := "#!/bin/sh\n"
	if p.Bootstrap != nil && p.Bootstrap.Script != "" {
		script = p.Bootstrap.Script
	}
	first := aShell.FindString(script)
	if first == "" {
		return nil, protocol.Invalid("bootstrap", "At Oracle Cloud the first script has to be one for the shell, starting with a line like #!/bin/bash.")
	}
	packed := module.Packed(first + opening + script[len(first):])
	if over := len(packed) - maxScript; over > 0 {
		return nil, protocol.Invalid("bootstrap", "The first script is too long for Oracle Cloud by %d bytes, even compressed.", over)
	}
	keys := []string{}
	for _, k := range p.SSHKeys {
		if k.PublicKey != "" {
			keys = append(keys, strings.TrimSpace(k.PublicKey))
		}
	}
	out := map[string]string{"user_data": base64.StdEncoding.EncodeToString(packed)}
	if len(keys) > 0 {
		out["ssh_authorized_keys"] = strings.Join(keys, "\n")
	}
	size := 0
	for k, v := range out {
		size += len(k) + len(v)
	}
	if size > maxMetadata {
		return nil, protocol.Invalid("sshKeys", "The keys and the first script are too long together for Oracle Cloud.")
	}
	return out, nil
}

// placed decides the subnet and the zones to try. Oracle does not bill what
// zones of a region send each other, so when nobody chose one a server can go
// wherever there is room.
func (r region) placed(ctx context.Context, a account, op *creation, zone string, zones []string) error {
	p, st := &op.Params, &op.State
	n, there, err := a.network(ctx, p.Networks[0].Ref)
	if protocol.Is(err, protocol.NotFound) {
		return protocol.Invalid("networks", "There is no such network at Oracle Cloud.")
	}
	if err != nil {
		return err
	}
	if there.name != r.name {
		return protocol.Invalid("networks", "The network is in %s, and the server would be in %s.", there.name, r.name)
	}
	subnet, err := r.subnetFor(ctx, n, p.Networks[0].Subnet)
	if err != nil {
		return err
	}
	bound, err := r.bound(ctx, op)
	if err != nil {
		return err
	}
	for _, only := range append(bound, zone, short(value(subnet.AvailabilityDomain))) {
		zones = slices.DeleteFunc(zones, func(z string) bool { return only != "" && z != only })
	}
	if len(zones) == 0 {
		return protocol.Invalid("machine", "%s is not offered in %s.", p.Machine, cmp.Or(zone, "the zone of the network"))
	}
	st.Subnet, st.Zone, st.Zones = value(subnet.Id), zones[0], zones[1:]
	if err := r.shut(ctx, n, subnet); err != nil {
		return err
	}
	return a.walled(ctx, p.Firewalls, n)
}

// subnetFor is the subnet that was asked for, or the first of the network.
func (r region) subnetFor(ctx context.Context, n core.Vcn, asked string) (core.Subnet, error) {
	all, err := r.subnets(ctx)
	if err != nil {
		return core.Subnet{}, err
	}
	all = slices.DeleteFunc(all, func(s core.Subnet) bool {
		return value(s.VcnId) != value(n.Id) || asked != "" && value(s.Id) != asked && value(s.CidrBlock) != asked || s.LifecycleState == core.SubnetLifecycleStateTerminating
	})
	if len(all) == 0 {
		return core.Subnet{}, protocol.Invalid("networks", "The network has no such subnet to put the server in.")
	}
	return slices.MinFunc(all, func(x, y core.Subnet) int {
		return cmp.Compare(value(x.VirtualRouterIp), value(y.VirtualRouterIp))
	}), nil
}

// bound are the zones of the volumes an earlier try left: they stay there, and
// the server goes where they are.
func (r region) bound(ctx context.Context, op *creation) ([]string, error) {
	kept, err := r.volumes(ctx)
	out := []string{}
	for _, v := range kept {
		if r.ofVolume(v).carries(contract.Labels{contract.LabelInstallation: op.Installation, contract.LabelKey: op.Key}) {
			out = append(out, short(value(v.AvailabilityDomain)))
		}
	}
	return out, err
}

// walled refuses firewalls of another network.
func (a account) walled(ctx context.Context, refs []contract.Ref, n core.Vcn) error {
	for _, ref := range refs {
		g, _, err := a.wall(ctx, ref)
		if protocol.Is(err, protocol.NotFound) {
			return protocol.Invalid("firewalls", "One of the firewalls is not at Oracle Cloud.")
		}
		if err != nil {
			return err
		}
		if value(g.VcnId) != value(n.Id) {
			return protocol.Invalid("firewalls", "The firewall %s is in another network than the server.", value(g.DisplayName))
		}
	}
	return nil
}

// shut refuses a network that lets somebody in whatever the firewalls say. The
// ones made here are closed already.
func (r region) shut(ctx context.Context, n core.Vcn, s core.Subnet) error {
	if r.ofNetwork(n).labels[contract.LabelManagedBy] == contract.ManagedByFlui {
		return nil
	}
	for _, id := range s.SecurityListIds {
		door, err := r.network.GetSecurityList(ctx, core.GetSecurityListRequest{SecurityListId: &id})
		if err != nil {
			return said(err)
		}
		if slices.ContainsFunc(door.IngressSecurityRules, func(one core.IngressSecurityRule) bool { return value(one.Protocol) != icmp }) {
			return protocol.Invalid("networks", "The network %s has a security list that lets others in, and no firewall can close it. Use a network made by Flui, or empty that list.", value(n.DisplayName))
		}
	}
	return nil
}

// namesFree looks before anything is made, so that a taken name leaves
// nothing to clean up.
func (r region) namesFree(ctx context.Context, op *creation) error {
	if _, err := module.Tags(op.Labels(mainRole, op.Params.Labels)); err != nil {
		return err
	}
	if _, err := r.theServer(op, account{}).find(ctx, mine(op, mainRole)); err != nil {
		return err
	}
	for _, v := range op.Params.Volumes {
		if _, err := module.Tags(op.Labels(v.Role, v.Labels)); err != nil {
			return err
		}
		if _, err := r.theVolume(op, v, "").find(ctx, mine(op, v.Role)); err != nil {
			return err
		}
	}
	return nil
}

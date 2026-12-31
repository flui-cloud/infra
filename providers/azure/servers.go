package azure

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v13"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	initialUser = "ubuntu"
	// smallest is the size of the image, which the first disk cannot be under.
	smallest = 30
	// maxScript is what the first script of a server holds before it is written
	// as text.
	maxScript  = 65535
	maxVolumes = 32

	cardRole    = "card"
	fixedRole   = "public"
	addressRole = "address"
)

type creation = steps.Op[contract.CreateServerParams, state]

var createServer = creating("prepare", map[string]action[contract.CreateServerParams]{
	"prepare": prepare,
	"ready":   prepared("address", func(op *creation) string { return op.State.Region }),
	"address": makeAddress,
	"card":    makeCard,
	"volumes": makeVolume,
	"server":  makeServer,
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
	if st.Region, st.Zone = r.name, zone; p.Location != "" && regionOf(p.Location) != r.name {
		return steps.Next{}, protocol.Invalid("zone", "%s is not in %s.", p.Zone, p.Location)
	}
	m, err := a.machine(ctx, r.name, p.Machine)
	if err != nil {
		return steps.Next{}, err
	}
	if err := m.fits(zone, len(p.Volumes)); err != nil {
		return steps.Next{}, err
	}
	if err := a.roomFor(ctx, r.name, m); err != nil {
		return steps.Next{}, err
	}
	st.ARM = m.arch == contract.ARM
	if err := a.placed(ctx, op); err != nil {
		return steps.Next{}, err
	}
	return steps.Go("ready"), a.namesFree(ctx, op)
}

// asked refuses what can be told wrong without asking Azure.
func asked(p *contract.CreateServerParams) error {
	switch {
	case p.Name == "":
		return protocol.Invalid("name", "The server needs a name.")
	case len(p.Networks) != 1:
		return protocol.Invalid("networks", "A server in Azure is in one network.")
	case p.Networks[0].Address != nil:
		return protocol.Invalid("networks", "This module lets Azure choose the private address of a server.")
	case p.PublicAddress != "" && p.PublicAddress != contract.NoAddress && p.PublicAddress != contract.FixedAddress:
		return protocol.Invalid("publicAddress", "A server has no public address, or a fixed one, or the ordinary one.")
	case len(p.Volumes) > maxVolumes:
		return protocol.Invalid("volumes", "A server can have at most %d volumes.", maxVolumes)
	case len(p.Firewalls) > 1:
		return protocol.Invalid("firewalls", "A server in Azure is behind one firewall only.")
	case p.DiskGb != 0 && p.DiskGb < smallest:
		return protocol.Invalid("diskGb", "The first disk in Azure has at least %d GB.", smallest)
	case p.Bootstrap != nil && len(p.Bootstrap.Script) > maxScript:
		return protocol.Invalid("bootstrap", "The first script is too long for Azure by %d bytes.", len(p.Bootstrap.Script)-maxScript)
	case len(keysOf(p)) == 0:
		return protocol.Invalid("sshKeys", "Azure makes a server only with an SSH key or a password. Give at least one key.")
	}
	for _, v := range p.Volumes {
		if v.SizeGb < 1 {
			return protocol.Invalid("volumes", "The volume %s needs a size.", v.Name)
		}
	}
	_, err := image(p.Image, false)
	return err
}

func keysOf(p *contract.CreateServerParams) []string {
	out := []string{}
	for _, k := range p.SSHKeys {
		if text := strings.TrimSpace(k.PublicKey); text != "" && !slices.Contains(out, text) {
			out = append(out, text)
		}
	}
	return out
}

// placed looks at where the server goes.
func (a account) placed(ctx context.Context, op *creation) error {
	p, st := &op.Params, &op.State
	in := p.Networks[0]
	n, err := byRef(ctx, in.Ref, "network", a.network, ofNetwork)
	if protocol.Is(err, protocol.NotFound) {
		return protocol.Invalid("networks", "There is no such network in Azure.")
	}
	if err != nil {
		return err
	}
	if where := ofNetwork(n).region; where != st.Region {
		return protocol.Invalid("networks", "The network is in %s, and the server would be in %s.", where, st.Region)
	}
	for _, s := range toNetwork(n, nil, nil).Subnets {
		if in.Subnet == "" || strings.EqualFold(s.ID, in.Subnet) || s.Range == in.Subnet {
			st.Subnet = value(n.Name) + "/subnets/" + s.ID
			break
		}
	}
	if st.Subnet == "" {
		return protocol.Invalid("networks", "The network has no such subnet to put the server in.")
	}
	if len(p.Firewalls) == 0 {
		return nil
	}
	return a.walled(ctx, p.Firewalls[0], st)
}

func (a account) walled(ctx context.Context, ref contract.Ref, st *state) error {
	g, err := byRef(ctx, ref, "firewall", a.wall, ofWall)
	if protocol.Is(err, protocol.NotFound) {
		return protocol.Invalid("firewalls", "The firewall is not in Azure.")
	}
	if err != nil {
		return err
	}
	if t := ofWall(g); t.region != st.Region {
		return protocol.Invalid("firewalls", "The firewall %s is in %s, and the server would be in %s.", t.title, t.region, st.Region)
	}
	st.Wall = value(g.Name)
	return nil
}

// namesFree looks before anything is made, so that a taken name leaves nothing
// to clean up. What an earlier try left decides the mark: its card and its
// address already say which server they are of.
func (a account) namesFree(ctx context.Context, op *creation) error {
	if err := a.earlier(ctx, op); err != nil {
		return err
	}
	taken := map[string]bool{}
	for _, v := range op.Params.Volumes {
		m := a.theVolume(op, v)
		if taken[m.name] {
			return protocol.Invalid("volumes", "Two volumes are called %s.", v.Name)
		}
		taken[m.name] = true
		if _, err := m.find(ctx, mine(op, m.role)); err != nil {
			return err
		}
		if _, err := m.tags(op.Labels(m.role, m.more), op.State.Mark); err != nil {
			return err
		}
	}
	_, err := a.theServer(op).tags(op.Labels(mainRole, op.Params.Labels), op.State.Mark)
	return err
}

// earlier takes over the mark of what an earlier try left.
func (a account) earlier(ctx context.Context, op *creation) error {
	kept := ""
	for _, m := range []making{a.theServer(op), a.theCard(op), a.theAddress(op)} {
		m.server = ""
		t, err := m.find(ctx, mine(op, m.role))
		if err != nil {
			return err
		}
		if t != nil && kept == "" {
			_, kept, _ = strings.Cut(cmp.Or(t.server, t.id), ":")
		}
	}
	op.State.Mark = cmp.Or(kept, op.State.Mark)
	return nil
}

// serverID is what the server will be called: its parts say it before it is
// there.
func serverID(op *creation) string { return marked(named(op.Params.Name), op.State.Mark) }

func (a account) theAddress(op *creation) making {
	role := addressRole
	if op.Params.PublicAddress == contract.FixedAddress {
		role = fixedRole
	}
	m := a.anAddress(partName(named(op.Params.Name), role, mine(op, role)), op.Params.Name, op.State.Region)
	m.role, m.more, m.server = role, op.Params.Labels, serverID(op)
	return m
}

// anAddress is one that stays the same as long as it is there, on a server or
// not: Azure has no other kind any more.
func (a account) anAddress(name, title, region string) making {
	return making{kind: contract.TypeAddress, title: title, name: name, place: region, doing: "Making the public address",
		get: seen(a.address, ofAddress, name),
		ask: func(ctx context.Context, tags map[string]*string) error {
			_, err := a.addresses.BeginCreateOrUpdate(ctx, a.group, name, armnetwork.PublicIPAddress{Location: &region, Tags: tags, SKU: &armnetwork.PublicIPAddressSKU{Name: new(armnetwork.PublicIPAddressSKUNameStandard)},
				Properties: &armnetwork.PublicIPAddressPropertiesFormat{PublicIPAllocationMethod: new(armnetwork.IPAllocationMethodStatic), PublicIPAddressVersion: new(armnetwork.IPVersionIPv4)}}, nil)
			return err
		}}
}

func makeAddress(ctx context.Context, a account, op *creation) (steps.Next, error) {
	if op.Params.PublicAddress == contract.NoAddress {
		return steps.Go("card"), nil
	}
	_, wait, err := create(ctx, op, a.theAddress(op))
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("card"), nil
}

func (a account) theCard(op *creation) making {
	p, st := &op.Params, &op.State
	name := partName(named(p.Name), cardRole, mine(op, cardRole))
	return making{kind: contract.TypeInterface, role: cardRole, title: p.Name, name: name, place: st.Region, more: p.Labels, server: serverID(op), doing: "Making the network card",
		get: seen(a.card, ofCard, name),
		ask: func(ctx context.Context, tags map[string]*string) error {
			face := &armnetwork.InterfaceIPConfigurationPropertiesFormat{Primary: new(true), PrivateIPAllocationMethod: new(armnetwork.IPAllocationMethodDynamic), Subnet: &armnetwork.Subnet{ID: a.link(linkNetwork, st.Subnet)}}
			if p.PublicAddress != contract.NoAddress {
				face.PublicIPAddress = &armnetwork.PublicIPAddress{ID: a.link(linkAddress, a.theAddress(op).name)}
			}
			card := armnetwork.Interface{Location: &st.Region, Tags: tags, Properties: &armnetwork.InterfacePropertiesFormat{
				IPConfigurations: []*armnetwork.InterfaceIPConfiguration{{Name: new(mainRole), Properties: face}}}}
			if st.Wall != "" {
				card.Properties.NetworkSecurityGroup = &armnetwork.SecurityGroup{ID: a.link(linkWall, st.Wall)}
			}
			_, err := a.cards.BeginCreateOrUpdate(ctx, a.group, name, card, nil)
			return err
		}}
}

func makeCard(ctx context.Context, a account, op *creation) (steps.Next, error) {
	_, wait, err := create(ctx, op, a.theCard(op))
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("volumes"), nil
}

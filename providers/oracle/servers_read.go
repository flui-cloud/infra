package oracle

import (
	"cmp"
	"context"
	"slices"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

var statuses = map[core.InstanceLifecycleStateEnum]contract.ServerStatus{
	core.InstanceLifecycleStateProvisioning: contract.ServerCreating, core.InstanceLifecycleStateStarting: contract.ServerStarting,
	core.InstanceLifecycleStateRunning: contract.ServerRunning, core.InstanceLifecycleStateStopping: contract.ServerStopping,
	core.InstanceLifecycleStateStopped: contract.ServerStopped, core.InstanceLifecycleStateTerminating: contract.ServerDeleting,
	// Being moved to another machine, or copied to an image, it does not run.
	core.InstanceLifecycleStateMoving: contract.ServerStopped, core.InstanceLifecycleStateCreatingImage: contract.ServerStopped,
}

// scene is what stands around the servers, which do not name any of it.
type scene struct {
	cards    map[string]*core.Vnic
	joins    []core.VolumeAttachment
	volumes  map[string]core.Volume
	networks map[string]string
}

// looking keeps Oracle from asking to slow down.
var looking = make(chan struct{}, 8)

func (r region) vnic(ctx context.Context, id string) (*core.Vnic, error) {
	select {
	case looking <- struct{}{}:
		defer func() { <-looking }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	out, err := r.network.GetVnic(ctx, core.GetVnicRequest{VnicId: &id})
	if err = said(err); protocol.Is(err, protocol.NotFound) {
		return nil, nil
	}
	return &out.Vnic, err
}

// scene reads what is around one server, or around all of them.
func (r region) scene(ctx context.Context, server *string) (scene, error) {
	var plugs []core.VnicAttachment
	var volumes []core.Volume
	var subnets []core.Subnet
	out := scene{cards: map[string]*core.Vnic{}, volumes: map[string]core.Volume{}, networks: map[string]string{}}
	err := module.Together(ctx, module.Into(&out.joins, r.joins), module.Into(&volumes, r.volumes), module.Into(&subnets, r.subnets),
		module.Into(&plugs, func(ctx context.Context) ([]core.VnicAttachment, error) { return r.plugs(ctx, server) }))
	if err != nil {
		return out, err
	}
	ids := []string{}
	for _, p := range plugs {
		ids = append(ids, value(p.VnicId))
	}
	cards, err := module.Everywhere(ctx, ids, r.vnic)
	for n, card := range cards {
		if card != nil && (value(card.IsPrimary) || out.cards[value(plugs[n].InstanceId)] == nil) {
			out.cards[value(plugs[n].InstanceId)] = card
		}
	}
	for _, v := range volumes {
		out.volumes[value(v.Id)] = v
	}
	for _, s := range subnets {
		out.networks[value(s.Id)] = value(s.VcnId)
	}
	return out, err
}

func (r region) toServer(i core.Instance, around scene) contract.Server {
	t := r.ofServer(i)
	out := contract.Server{Ref: t.ref(), Name: t.name, Machine: machineOf(i), Zone: short(value(i.AvailabilityDomain)), Architecture: architecture(value(i.Shape)),
		Status: cmp.Or(statuses[i.LifecycleState], contract.ServerUnknown), ProviderStatus: string(i.LifecycleState), Addresses: contract.Addresses{Private: []contract.PrivateAddress{}},
		Labels: t.labels, InitialUser: initialUser, CreatedAt: &t.made, Volumes: []contract.AttachedVolume{}}
	if card := around.cards[t.id]; card != nil {
		ip := value(card.PublicIp)
		// An ordinary address outlives a stop too, but not the server.
		out.Addresses.Public4, out.Addresses.Public4Survives = ip, ip != ""
		if inside := value(card.PrivateIp); inside != "" {
			out.Addresses.Private = append(out.Addresses.Private, contract.PrivateAddress{Network: around.networks[value(card.SubnetId)], IP: inside})
		}
	}
	for _, j := range around.joins {
		v, there := around.volumes[value(j.GetVolumeId())]
		if !there || value(j.GetInstanceId()) != t.id || j.GetLifecycleState() != core.VolumeAttachmentLifecycleStateAttached {
			continue
		}
		of := r.ofVolume(v)
		out.Volumes = append(out.Volumes, contract.AttachedVolume{Ref: of.ref(), Role: of.labels[contract.LabelRole], Device: value(j.GetDevice()), SizeGb: int(value(v.SizeInGBs))})
	}
	slices.SortFunc(out.Volumes, func(x, y contract.AttachedVolume) int { return cmp.Compare(x.Device, y.Device) })
	return out
}

func listServers(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.ServersResult, error) {
	out := contract.ServersResult{Servers: []contract.Server{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := everywhere(ctx, a, func(ctx context.Context, r region) ([]contract.Server, error) {
		all, err := r.servers(ctx)
		if err != nil || len(all) == 0 {
			return nil, err
		}
		around, err := r.scene(ctx, nil)
		here := []contract.Server{}
		for _, i := range all {
			if err == nil && r.ofServer(i).carries(p.Labels) {
				here = append(here, r.toServer(i, around))
			}
		}
		return here, err
	})
	out.Servers = append(out.Servers, found...)
	return out, err
}

func (r region) fullServer(ctx context.Context, i core.Instance) (contract.Server, error) {
	around, err := r.scene(ctx, i.Id)
	return r.toServer(i, around), err
}

func getServer(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Server, error) {
	a, err := open(c)
	if err != nil {
		return contract.Server{}, err
	}
	i, r, err := a.server(ctx, p.Ref)
	if err != nil {
		return contract.Server{}, err
	}
	return r.fullServer(ctx, i)
}

// card is the network card of a server, or nothing while it has none yet.
func (r region) card(ctx context.Context, i core.Instance) (*core.Vnic, error) {
	plugs, err := r.plugs(ctx, i.Id)
	if err != nil {
		return nil, err
	}
	var first *core.Vnic
	for _, p := range plugs {
		card, err := r.vnic(ctx, value(p.VnicId))
		if err != nil {
			return nil, err
		}
		if card != nil && (first == nil || value(card.IsPrimary)) {
			first = card
		}
	}
	return first, nil
}

// inner is the private address of a server a public one can be put on.
func (r region) inner(ctx context.Context, i core.Instance) (*core.PrivateIp, error) {
	card, err := r.card(ctx, i)
	if card == nil || err != nil {
		return nil, err
	}
	out, err := r.network.ListPrivateIps(ctx, core.ListPrivateIpsRequest{VnicId: card.Id})
	if err != nil {
		return nil, said(err)
	}
	for _, one := range out.Items {
		if value(one.IsPrimary) {
			return &one, nil
		}
	}
	return nil, nil
}

package azure

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v13"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

var statuses = map[string]contract.ServerStatus{"creating": contract.ServerCreating, "starting": contract.ServerStarting, "running": contract.ServerRunning, "stopping": contract.ServerStopping,
	// Stopped from the inside a server goes on being billed, and it is off all
	// the same.
	"stopped": contract.ServerStopped, "deallocating": contract.ServerStopping, "deallocated": contract.ServerStopped}

// powerOf is whether a server runs, in Azure's words.
func powerOf(v *armcompute.VirtualMachine) string {
	for _, s := range orNew(orNew(v.Properties).InstanceView).Statuses {
		if at, found := strings.CutPrefix(value(s.Code), "PowerState/"); found {
			return at
		}
	}
	return ""
}

// comingUp is whether the server started so recently that its system may not
// listen yet.
func comingUp(v *armcompute.VirtualMachine) bool {
	if powerOf(v) != "running" {
		return false
	}
	for _, s := range orNew(orNew(v.Properties).InstanceView).Statuses {
		if strings.HasPrefix(value(s.Code), "ProvisioningState/") && s.Time != nil {
			return time.Since(*s.Time).Abs() < booting
		}
	}
	return false
}

func statusOf(v *armcompute.VirtualMachine) (contract.ServerStatus, string) {
	power, state := powerOf(v), ofServer(v).state
	switch {
	case state == deleting:
		return contract.ServerDeleting, state
	case state == "Creating":
		return contract.ServerCreating, state
	case state == failed && power != "running":
		return contract.ServerFailed, state
	}
	return cmp.Or(statuses[power], contract.ServerUnknown), cmp.Or(power, state)
}

// device is the path a server gives to a volume by its number, whatever order
// they come up in.
func device(lun *int32) string { return "/dev/disk/azure/scsi1/lun" + strconv.Itoa(int(value(lun))) }

// scene is what stands around the servers, which only name it.
type scene struct {
	cards     []*armnetwork.Interface
	addresses []*armnetwork.PublicIPAddress
	volumes   []*armcompute.Disk
	networks  []*armnetwork.VirtualNetwork
}

func (a account) scene(ctx context.Context) (scene, error) {
	var s scene
	err := module.Together(ctx, module.Into(&s.cards, a.allCards), module.Into(&s.addresses, a.allAddresses), module.Into(&s.volumes, a.allVolumes), module.Into(&s.networks, a.allNetworks))
	return s, err
}

// addressesOf reads them from the card of the server.
func (s scene) addressesOf(v *armcompute.VirtualMachine) contract.Addresses {
	out := contract.Addresses{Private: []contract.PrivateAddress{}}
	at := slices.IndexFunc(s.cards, func(c *armnetwork.Interface) bool {
		return leaf(orNew(orNew(c.Properties).VirtualMachine).ID) == leaf(v.Name)
	})
	if at < 0 {
		return out
	}
	face := facing(s.cards[at])
	for _, p := range s.addresses {
		if face.PublicIPAddress != nil && leaf(p.Name) == leaf(face.PublicIPAddress.ID) {
			out.Public4 = value(orNew(p.Properties).IPAddress)
			out.Public4Survives = out.Public4 != ""
		}
	}
	name, _ := within(s.cards[at])
	for _, n := range s.networks {
		if ip := value(face.PrivateIPAddress); ip != "" && leaf(n.Name) == name {
			out.Private = append(out.Private, contract.PrivateAddress{Network: ofNetwork(n).id, IP: ip})
		}
	}
	return out
}

func (s scene) volumesOf(v *armcompute.VirtualMachine) []contract.AttachedVolume {
	out := []contract.AttachedVolume{}
	for _, j := range orNew(orNew(v.Properties).StorageProfile).DataDisks {
		at := slices.IndexFunc(s.volumes, func(d *armcompute.Disk) bool { return leaf(d.Name) == leaf(orNew(j.ManagedDisk).ID) })
		if at < 0 || value(j.ToBeDetached) {
			continue
		}
		of := ofDisk(s.volumes[at])
		out = append(out, contract.AttachedVolume{Ref: of.ref(), Role: of.labels[contract.LabelRole], Device: device(j.Lun), SizeGb: int(value(orNew(s.volumes[at].Properties).DiskSizeGB))})
	}
	return out
}

func toServer(v *armcompute.VirtualMachine, around scene) contract.Server {
	t, p := ofServer(v), orNew(v.Properties)
	out := contract.Server{Ref: t.ref(), Name: t.title, Machine: string(value(orNew(p.HardwareProfile).VMSize)), Zone: zoneOf(t.region, v.Zones), Addresses: around.addressesOf(v),
		Labels: t.labels, InitialUser: cmp.Or(value(orNew(p.OSProfile).AdminUsername), initialUser), CreatedAt: p.TimeCreated, Volumes: around.volumesOf(v)}
	out.Architecture = architecture(out.Machine)
	out.Status, out.ProviderStatus = statusOf(v)
	return out
}

// atOnce keeps Azure from asking to slow down.
var atOnce = make(chan struct{}, 8)

// watched reads whether a server runs, which a list does not say. One that
// went in the meantime is nothing.
func (a account) watched(ctx context.Context, name string) (*armcompute.VirtualMachine, error) {
	select {
	case atOnce <- struct{}{}:
		defer func() { <-atOnce }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	v, err := a.vm(ctx, name)
	if protocol.Is(err, protocol.NotFound) {
		return nil, nil
	}
	return v, err
}

func listServers(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.ServersResult, error) {
	out := contract.ServersResult{Servers: []contract.Server{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	all, err := a.allServers(ctx)
	if err != nil {
		return out, err
	}
	names := []string{}
	for _, v := range all {
		if ofServer(v).carries(p.Labels) {
			names = append(names, value(v.Name))
		}
	}
	if len(names) == 0 {
		return out, nil
	}
	var around scene
	err = module.Together(ctx, func(ctx context.Context) (err error) {
		around, err = a.scene(ctx)
		return err
	}, func(ctx context.Context) (err error) {
		all, err = module.Everywhere(ctx, names, a.watched)
		return err
	})
	for _, v := range all {
		if err == nil && v != nil {
			out.Servers = append(out.Servers, toServer(v, around))
		}
	}
	return out, err
}

func (a account) fullServer(ctx context.Context, v *armcompute.VirtualMachine) (contract.Server, error) {
	around, err := a.scene(ctx)
	return toServer(v, around), err
}

func getServer(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Server, error) {
	a, err := open(c)
	if err != nil {
		return contract.Server{}, err
	}
	v, err := byRef(ctx, p.Ref, "server", a.vm, ofServer)
	if err != nil {
		return contract.Server{}, err
	}
	return a.fullServer(ctx, v)
}

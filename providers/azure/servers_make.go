package azure

import (
	"cmp"
	"context"
	"encoding/base64"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// images are the ones of Canonical, for either kind of processor.
var images = map[contract.Image][3]string{
	{OS: "ubuntu", Version: "24.04"}: {"ubuntu-24_04-lts", "server", "server-arm64"},
	{OS: "ubuntu", Version: "22.04"}: {"0001-com-ubuntu-server-jammy", "22_04-lts-gen2", "22_04-lts-arm64"},
}

func image(asked contract.Image, arm bool) (*armcompute.ImageReference, error) {
	one, there := images[asked]
	if !there {
		return nil, protocol.Invalid("image", "%s %s is not offered in Azure by this module.", asked.OS, asked.Version)
	}
	kind := one[1]
	if arm {
		kind = one[2]
	}
	return &armcompute.ImageReference{Publisher: new("Canonical"), Offer: &one[0], SKU: &kind, Version: new("latest")}, nil
}

// zones is the zone of a server and of its volumes, or none: then Azure puts
// them where there is room.
func (s *state) zones() []*string {
	if s.Zone == "" {
		return nil
	}
	return []*string{&s.Zone}
}

func (a account) theVolume(op *creation, v contract.VolumeToCreate) making {
	name := named(v.Name)
	return making{kind: contract.TypeVolume, role: v.Role, title: v.Name, name: name, place: op.State.Region, more: v.Labels, doing: "Making the volumes",
		get: seen(a.disk, ofDisk, name),
		ask: func(ctx context.Context, tags map[string]*string) error {
			_, err := a.disks.BeginCreateOrUpdate(ctx, a.group, name, armcompute.Disk{Location: &op.State.Region, Tags: tags, Zones: op.State.zones(), SKU: &armcompute.DiskSKU{Name: new(armcompute.DiskStorageAccountTypesStandardSSDLRS)},
				Properties: &armcompute.DiskProperties{CreationData: &armcompute.CreationData{CreateOption: new(armcompute.DiskCreateOptionEmpty)}, DiskSizeGB: new(int32(v.SizeGb)),
					// Its content can be read from outside only by who is let in.
					NetworkAccessPolicy: new(armcompute.NetworkAccessPolicyDenyAll), PublicNetworkAccess: new(armcompute.PublicNetworkAccessDisabled)}}, nil)
			return err
		}}
}

func makeVolume(ctx context.Context, a account, op *creation) (steps.Next, error) {
	if op.State.Index >= len(op.Params.Volumes) {
		return steps.Go("server"), nil
	}
	_, wait, err := create(ctx, op, a.theVolume(op, op.Params.Volumes[op.State.Index]))
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	op.State.Index++
	return steps.Go("volumes"), nil
}

func (a account) theServer(op *creation) making {
	p := &op.Params
	name := named(p.Name)
	return making{kind: contract.TypeServer, role: mainRole, title: p.Name, name: name, place: op.State.Region, more: p.Labels, doing: "Waiting for the server to start",
		get: seen(a.vm, ofServer, name),
		ask: func(ctx context.Context, tags map[string]*string) error {
			order, err := a.order(op, name)
			if err != nil {
				return err
			}
			order.Tags = tags
			_, err = a.vms.BeginCreateOrUpdate(ctx, a.group, name, order, &armcompute.VirtualMachinesClientBeginCreateOrUpdateOptions{IfNoneMatch: new("*")})
			return err
		},
		why: func(ctx context.Context) error {
			v, err := a.vm(ctx, name)
			if err != nil {
				return err
			}
			return broken(v)
		}}
}

// order is what Azure is asked for.
func (a account) order(op *creation, name string) (armcompute.VirtualMachine, error) {
	p, st := &op.Params, &op.State
	from, err := image(p.Image, st.ARM)
	if err != nil {
		return armcompute.VirtualMachine{}, err
	}
	keys := []*armcompute.SSHPublicKey{}
	for _, k := range keysOf(p) {
		keys = append(keys, &armcompute.SSHPublicKey{KeyData: &k, Path: new("/home/" + initialUser + "/.ssh/authorized_keys")})
	}
	system := &armcompute.OSProfile{ComputerName: &name, AdminUsername: new(initialUser), LinuxConfiguration: &armcompute.LinuxConfiguration{
		DisablePasswordAuthentication: new(true), SSH: &armcompute.SSHConfiguration{PublicKeys: keys}}}
	if p.Bootstrap != nil && p.Bootstrap.Script != "" {
		system.CustomData = new(base64.StdEncoding.EncodeToString([]byte(p.Bootstrap.Script)))
	}
	disks := []*armcompute.DataDisk{}
	for i, v := range p.Volumes {
		disks = append(disks, &armcompute.DataDisk{Lun: new(int32(i)), CreateOption: new(armcompute.DiskCreateOptionTypesAttach), DeleteOption: new(armcompute.DiskDeleteOptionTypesDetach),
			Caching: new(armcompute.CachingTypesNone), ManagedDisk: &armcompute.ManagedDiskParameters{ID: a.link(linkDisk, a.theVolume(op, v).name)}})
	}
	return armcompute.VirtualMachine{Location: &st.Region, Zones: st.zones(), Properties: &armcompute.VirtualMachineProperties{
		HardwareProfile: &armcompute.HardwareProfile{VMSize: new(armcompute.VirtualMachineSizeTypes(p.Machine))},
		OSProfile:       system,
		StorageProfile: &armcompute.StorageProfile{ImageReference: from, DataDisks: disks,
			// With the other kind of controller a volume has no name of its own.
			DiskControllerType: new(armcompute.DiskControllerTypesSCSI),
			OSDisk: &armcompute.OSDisk{CreateOption: new(armcompute.DiskCreateOptionTypesFromImage), DeleteOption: new(armcompute.DiskDeleteOptionTypesDelete), DiskSizeGB: new(int32(cmp.Or(p.DiskGb, smallest))),
				ManagedDisk: &armcompute.ManagedDiskParameters{StorageAccountType: new(armcompute.StorageAccountTypesStandardSSDLRS)}}},
		NetworkProfile: &armcompute.NetworkProfile{NetworkInterfaces: []*armcompute.NetworkInterfaceReference{{ID: a.link(linkCard, a.theCard(op).name),
			Properties: &armcompute.NetworkInterfaceReferenceProperties{Primary: new(true), DeleteOption: new(armcompute.DeleteOptionsDelete)}}}},
	}}, nil
}

// broken is why a server that Azure had accepted did not come up. Only its
// view of the moment says it.
func broken(v *armcompute.VirtualMachine) error {
	for _, s := range orNew(orNew(v.Properties).InstanceView).Statuses {
		if reason, found := strings.CutPrefix(value(s.Code), "ProvisioningState/failed/"); found {
			message := plain(value(s.Message))
			return meaning(400, reason, message).From(reason, message)
		}
	}
	return nil
}

func makeServer(ctx context.Context, a account, op *creation) (steps.Next, error) {
	_, wait, err := create(ctx, op, a.theServer(op))
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("result"), nil
}

func result(ctx context.Context, a account, op *creation) (steps.Next, error) {
	v, err := a.vm(ctx, named(op.Params.Name))
	if err != nil {
		return steps.Next{}, err
	}
	out, err := a.fullServer(ctx, v)
	if err == nil && (out.Status != contract.ServerRunning || op.Params.PublicAddress != contract.NoAddress && out.Addresses.Public4 == "") {
		return waiting("Waiting for the server"), nil
	}
	return steps.Finish(out), err
}

package azure

import (
	"context"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

func toVolume(d *armcompute.Disk, servers []*armcompute.VirtualMachine) contract.Volume {
	t, p := ofDisk(d), orNew(d.Properties)
	out := contract.Volume{Ref: t.ref(), Name: t.title, SizeGb: int(value(p.DiskSizeGB)), Server: idOf(d.ManagedBy, servers), Labels: t.labels, CreatedAt: p.TimeCreated}
	for _, v := range servers {
		if out.Server == "" || ofServer(v).id != out.Server {
			continue
		}
		for _, j := range orNew(orNew(v.Properties).StorageProfile).DataDisks {
			if leaf(orNew(j.ManagedDisk).ID) == leaf(d.Name) {
				out.Device = device(j.Lun)
			}
		}
	}
	return out
}

func listVolumes(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.VolumesResult, error) {
	out := contract.VolumesResult{Volumes: []contract.Volume{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	var all []*armcompute.Disk
	var servers []*armcompute.VirtualMachine
	err = module.Together(ctx, module.Into(&all, a.allVolumes), module.Into(&servers, a.allServers))
	for _, d := range all {
		if err == nil && ofDisk(d).carries(p.Labels) {
			out.Volumes = append(out.Volumes, toVolume(d, servers))
		}
	}
	return out, err
}

func (a account) fullVolume(ctx context.Context, d *armcompute.Disk) (contract.Volume, error) {
	servers, err := a.allServers(ctx)
	return toVolume(d, servers), err
}

func getVolume(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Volume, error) {
	a, err := open(c)
	if err != nil {
		return contract.Volume{}, err
	}
	d, err := byRef(ctx, p.Ref, "volume", a.disk, ofDisk)
	if err != nil {
		return contract.Volume{}, err
	}
	return a.fullVolume(ctx, d)
}

var expandVolume = one(func(ctx context.Context, a account, op *steps.Op[contract.ExpandVolumeParams, state]) (steps.Next, error) {
	d, err := byRef(ctx, op.Params.Ref, "volume", a.disk, ofDisk)
	if err != nil {
		return steps.Next{}, err
	}
	switch s := ofDisk(d).state; {
	case s != succeeded && s != failed:
		return waiting("Growing the volume"), nil
	case int(value(orNew(d.Properties).DiskSizeGB)) >= op.Params.SizeGb:
		out, err := a.fullVolume(ctx, d)
		return steps.Finish(out), err
	}
	_, err = a.disks.BeginUpdate(ctx, a.group, value(d.Name), armcompute.DiskUpdate{Properties: &armcompute.DiskUpdateProperties{DiskSizeGB: new(int32(op.Params.SizeGb))}}, nil)
	return waiting("Growing the volume"), said(err)
})

// part takes a volume off its server.
func (a account) part(ctx context.Context, d *armcompute.Disk) error {
	v, err := a.vm(ctx, leaf(d.ManagedBy))
	if s := ofServer(v).state; err != nil || s != succeeded && s != failed {
		return module.Gone(err)
	}
	_, err = a.vms.BeginAttachDetachDataDisks(ctx, a.group, leaf(d.ManagedBy), armcompute.AttachDetachDataDisksRequest{DataDisksToDetach: []*armcompute.DataDisksToDetach{{DiskID: d.ID}}}, nil)
	return going(err)
}

var detachVolume = one(func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
	d, err := byRef(ctx, op.Params.Ref, "volume", a.disk, ofDisk)
	if protocol.Is(err, protocol.NotFound) {
		return steps.Finish(nil), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	if value(d.ManagedBy) == "" {
		return steps.Finish(toVolume(d, nil)), nil
	}
	return waiting("Taking the volume off its server"), a.part(ctx, d)
})

func (a account) dropVolume(ctx context.Context, t thing) error {
	if t.state == deleting {
		return nil
	}
	_, err := a.disks.BeginDelete(ctx, a.group, t.name, nil)
	return going(err)
}

// deleteVolume refuses a volume in use: taking it off its server is a choice
// of whoever asked.
var deleteVolume = one(func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
	d, err := byRef(ctx, op.Params.Ref, "volume", a.disk, ofDisk)
	if protocol.Is(err, protocol.NotFound) {
		return steps.Finish(nil), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	if value(d.ManagedBy) != "" {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "The volume is still in use by a server.")
	}
	return waiting("Deleting the volume"), a.dropVolume(ctx, ofDisk(d))
})

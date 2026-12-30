package oracle

import (
	"context"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// units are how fast a volume is, for every GB of it: Oracle's own default.
const units = 10

// growing marks a volume already asked to grow.
const growing = "grow"

// device is the path the server gives to the volume in a place, whatever
// order they come up in. The first disk has the one before.
func device(place int) string { return "/dev/oracleoci/oraclevd" + string(rune('b'+place)) }

func joinOf(joins []core.VolumeAttachment, volume *string) core.VolumeAttachment {
	for _, j := range joins {
		if value(j.GetVolumeId()) == value(volume) {
			return j
		}
	}
	return nil
}

func (r region) toVolume(v core.Volume, on core.VolumeAttachment) contract.Volume {
	t := r.ofVolume(v)
	out := contract.Volume{Ref: t.ref(), Name: t.name, SizeGb: int(value(v.SizeInGBs)), Labels: t.labels, CreatedAt: &t.made}
	if on != nil {
		out.Server, out.Device = value(on.GetInstanceId()), value(on.GetDevice())
	}
	return out
}

func listVolumes(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.VolumesResult, error) {
	out := contract.VolumesResult{Volumes: []contract.Volume{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := everywhere(ctx, a, func(ctx context.Context, r region) ([]contract.Volume, error) {
		var all []core.Volume
		var joins []core.VolumeAttachment
		err := module.Together(ctx, module.Into(&all, r.volumes), module.Into(&joins, r.joins))
		here := []contract.Volume{}
		for _, v := range all {
			if err == nil && r.ofVolume(v).carries(p.Labels) {
				here = append(here, r.toVolume(v, joinOf(joins, v.Id)))
			}
		}
		return here, err
	})
	out.Volumes = append(out.Volumes, found...)
	return out, err
}

// joined is a volume along with the server it is on.
func (a account) joined(ctx context.Context, ref contract.Ref) (core.Volume, core.VolumeAttachment, region, error) {
	v, r, err := a.volume(ctx, ref)
	if err != nil {
		return v, nil, r, err
	}
	joins, err := r.joins(ctx)
	return v, joinOf(joins, v.Id), r, err
}

func getVolume(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Volume, error) {
	a, err := open(c)
	if err != nil {
		return contract.Volume{}, err
	}
	v, on, r, err := a.joined(ctx, p.Ref)
	if err != nil {
		return contract.Volume{}, err
	}
	return r.toVolume(v, on), nil
}

var expandVolume = one(func(ctx context.Context, a account, op *steps.Op[contract.ExpandVolumeParams, state]) (steps.Next, error) {
	v, on, r, err := a.joined(ctx, op.Params.Ref)
	if err != nil {
		return steps.Next{}, err
	}
	doing := waiting("Growing the volume")
	switch {
	case v.LifecycleState != core.VolumeLifecycleStateAvailable:
		return doing, nil
	case int(value(v.SizeInGBs)) >= op.Params.SizeGb:
		return steps.Finish(r.toVolume(v, on)), nil
	case op.State.Asked[growing]:
		return doing, nil
	}
	_, err = r.storage.UpdateVolume(ctx, core.UpdateVolumeRequest{VolumeId: v.Id, UpdateVolumeDetails: core.UpdateVolumeDetails{SizeInGBs: new(int64(op.Params.SizeGb))}})
	if err == nil {
		op.State.ask(growing)
	}
	return doing, said(err)
})

// part takes a volume off its server.
func (r region) part(ctx context.Context, on core.VolumeAttachment) error {
	if on.GetLifecycleState() == core.VolumeAttachmentLifecycleStateDetaching {
		return nil
	}
	_, err := r.compute.DetachVolume(ctx, core.DetachVolumeRequest{VolumeAttachmentId: on.GetId()})
	return going(err)
}

func (r region) dropVolume(ctx context.Context, id string) error {
	_, err := r.storage.DeleteVolume(ctx, core.DeleteVolumeRequest{VolumeId: &id})
	return going(err)
}

var detachVolume = one(func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
	v, on, r, err := a.joined(ctx, op.Params.Ref)
	if protocol.Is(err, protocol.NotFound) {
		return steps.Finish(nil), nil
	}
	if err != nil || on == nil {
		return steps.Finish(r.toVolume(v, nil)), err
	}
	return waiting("Taking the volume off its server"), r.part(ctx, on)
})

// deleteVolume refuses a volume in use: taking it off its server is a choice
// of whoever asked.
var deleteVolume = one(func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
	v, on, r, err := a.joined(ctx, op.Params.Ref)
	if protocol.Is(err, protocol.NotFound) {
		return steps.Finish(nil), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	if on != nil && on.GetLifecycleState() == core.VolumeAttachmentLifecycleStateDetaching {
		return waiting("Taking the volume off its server"), nil
	}
	if on != nil {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "The volume is still in use by a server.")
	}
	if v.LifecycleState == core.VolumeLifecycleStateTerminating {
		return waiting("Deleting the volume"), nil
	}
	return waiting("Deleting the volume"), r.dropVolume(ctx, value(v.Id))
})

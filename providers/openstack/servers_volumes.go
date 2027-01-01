package openstack

import (
	"context"
	"slices"

	"github.com/flui-cloud/infra/contract"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const volumeReady = "volume-ready"

func makeVolume(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	st := &op.State
	if st.Volume >= len(op.Params.Volumes) {
		return steps.Go("result"), nil
	}
	v := op.Params.Volumes[st.Volume]
	_, wait, err := op.Create(ctx, steps.Creation{
		Type: contract.TypeVolume, Role: v.Role, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			return a.findVolume(ctx, st.Region, mine(op, v.Role), v.Name)
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			zone, err := a.storageZone(ctx, st.Region, st.Zone)
			if err != nil {
				return nil, err
			}
			one, err := a.CreateVolume(ctx, st.Region, v.Name, v.SizeGb, zone, op.Labels(v.Role, v.Labels))
			return made(one, err, st.Region, ofVolume)
		},
	})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go(volumeReady), nil
}

func waitVolume(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	r := op.Resource(contract.TypeVolume, op.Params.Volumes[op.State.Volume].Role)
	v, err := a.Volume(ctx, op.State.Region, r.ID)
	if err != nil {
		return shown(op, r, err)
	}
	server := op.Resource(contract.TypeServer, mainRole).ID
	switch {
	case failed(v):
		return steps.Next{}, protocol.Errorf(protocol.InvalidRequest, "The cloud could not make the volume %s.", r.Name).From("status", v.Status)
	case v.Status == "available":
		return steps.Go("volume-attach"), nil
	case v.Status == joined:
		for _, at := range v.Attachments {
			if at.ServerID == server {
				op.State.Volume++
				return steps.Go("volumes"), nil
			}
		}
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "The volume %s is in use by another server.", r.Name)
	}
	return steps.Wait(pace, patient, "Preparing the volume", tooSlow("The volume was not ready in time.")), nil
}

func attachVolume(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	server, r := op.Resource(contract.TypeServer, mainRole).ID, op.Resource(contract.TypeVolume, op.Params.Volumes[op.State.Volume].Role)
	there, err := a.Attachments(ctx, op.State.Region, server)
	if err != nil {
		return steps.Next{}, err
	}
	if !slices.ContainsFunc(there, func(at cloud.Attachment) bool { return at.VolumeID == r.ID }) {
		// A volume already asked for is no longer free, even before the server
		// shows it.
		if v, err := a.Volume(ctx, op.State.Region, r.ID); err != nil || v.Status != "available" {
			return steps.Go(volumeReady), err
		}
		if err := a.AttachVolume(ctx, op.State.Region, server, r.ID); err != nil {
			return steps.Next{}, err
		}
	}
	return steps.Go(volumeReady), nil
}

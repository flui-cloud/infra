package ovh

import (
	"context"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const volumeReady = "volume-ready"

func makeVolume(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	st := &op.State
	if st.Volume >= len(op.Params.Volumes) {
		return steps.Go("result"), nil
	}
	v := op.Params.Volumes[st.Volume]
	_, wait, err := op.Create(ctx, steps.Creation{
		Type: contract.TypeVolume, Role: v.Role, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			all, err := s.Volumes(ctx, st.Region)
			if err != nil {
				return nil, err
			}
			return pick(all, mine(op, v.Role), v.Name, func(one openstack.Volume) (contract.Labels, *contract.Resource) {
				return one.Metadata, volumeResource(one, st.Region)
			})
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			made, err := s.CreateVolume(ctx, st.Region, v.Name, v.SizeGb, st.Zone, op.Labels(v.Role, v.Labels))
			if err != nil {
				return nil, err
			}
			return &contract.Resource{Ref: contract.Ref{ID: made.ID, Location: st.Region}, Name: v.Name}, nil
		},
	})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go(volumeReady), nil
}

func waitVolume(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	r := op.Resource(contract.TypeVolume, op.Params.Volumes[op.State.Volume].Role)
	v, err := s.Volume(ctx, op.State.Region, r.ID)
	if err != nil && !(protocol.Is(err, protocol.NotFound) && op.Young(r, settle)) {
		return steps.Next{}, err
	}
	server := op.Resource(contract.TypeServer, mainRole).ID
	switch {
	case strings.HasPrefix(v.Status, "error"):
		return steps.Next{}, protocol.Errorf(protocol.InvalidRequest, "OVHcloud could not make the volume %s.", r.Name).From("status", v.Status)
	case v.Status == "available":
		return steps.Go("volume-attach"), nil
	case v.Status == inUse:
		for _, a := range v.Attachments {
			if a.ServerID == server {
				op.State.Volume++
				return steps.Go("volumes"), nil
			}
		}
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "The volume %s is in use by another server.", r.Name)
	}
	return steps.Wait(pace, patient, "Preparing the volume", tooSlow("The volume was not ready in time.")), nil
}

func attachVolume(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	server, r := op.Resource(contract.TypeServer, mainRole).ID, op.Resource(contract.TypeVolume, op.Params.Volumes[op.State.Volume].Role)
	there, err := s.Attachments(ctx, op.State.Region, server)
	if err != nil {
		return steps.Next{}, err
	}
	if !slices.ContainsFunc(there, func(a openstack.Attachment) bool { return a.VolumeID == r.ID }) {
		// A volume already asked for is no longer free, even before the server
		// shows it.
		if v, err := s.Volume(ctx, op.State.Region, r.ID); err != nil || v.Status != "available" {
			return steps.Go(volumeReady), err
		}
		if err := s.AttachVolume(ctx, op.State.Region, server, r.ID); err != nil {
			return steps.Next{}, err
		}
	}
	return steps.Go(volumeReady), nil
}

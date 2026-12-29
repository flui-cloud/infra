package aws

import (
	"context"
	"net/url"
	"strconv"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

func makeVolume(ctx context.Context, a account, op *creation) (steps.Next, error) {
	r, st := a.in(op.State.Region), &op.State
	if st.Volume >= len(op.Params.Volumes) {
		return steps.Go("result"), nil
	}
	v := op.Params.Volumes[st.Volume]
	_, wait, err := op.Create(ctx, steps.Creation{Type: contract.TypeVolume, Role: v.Role, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			return findOne(ctx, v.Name, mine(op, v.Role), r.Volumes, func(v aws.Volume) *contract.Resource { return volumeResource(v, r.Name) })
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			p := url.Values{"AvailabilityZone": {st.Zone}, "Size": {strconv.Itoa(v.SizeGb)}, "VolumeType": {"gp3"}, "ClientToken": {token(op, v.Role)}}
			tag(p, "volume", v.Name, op.Labels(v.Role, v.Labels), false)
			var made aws.Volume
			err := r.Do(ctx, "CreateVolume", p, &made)
			return &contract.Resource{Ref: contract.Ref{ID: made.ID, Location: r.Name}, Name: v.Name}, err
		}})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("volume-ready"), nil
}

func waitVolume(ctx context.Context, a account, op *creation) (steps.Next, error) {
	made := op.Resource(contract.TypeVolume, op.Params.Volumes[op.State.Volume].Role)
	v, err := volume(ctx, a.in(op.State.Region), made.ID)
	if err != nil {
		return early(op, steps.Next{}, err, made)
	}
	for _, at := range v.Attached {
		if at.Instance != theServer(op).ID {
			return steps.Next{}, protocol.Errorf(protocol.Conflict, "The volume %s is in use by another server.", made.Name)
		}
		if at.State == "attached" {
			op.State.Volume++
			return steps.Go("volumes"), nil
		}
	}
	switch v.State {
	case "available":
		return steps.Go("volume-attach"), nil
	case "error":
		return steps.Next{}, protocol.Errorf(protocol.InvalidRequest, "AWS could not make the volume %s.", made.Name)
	}
	return waiting("Preparing the volume", "The volume was not ready in time."), nil
}

// attachVolume asks once more after a lost answer without harm: AWS refuses a
// volume that is already joining.
func attachVolume(ctx context.Context, a account, op *creation) (steps.Next, error) {
	server, made := theServer(op), op.Resource(contract.TypeVolume, op.Params.Volumes[op.State.Volume].Role)
	err := a.in(op.State.Region).Do(ctx, "AttachVolume", url.Values{"VolumeId": {made.ID}, "InstanceId": {server.ID},
		"Device": {"/dev/sd" + string(letters[op.State.Volume])}}, nil)
	return early(op, steps.Go("volume-ready"), already(err, "VolumeInUse"), server, made)
}

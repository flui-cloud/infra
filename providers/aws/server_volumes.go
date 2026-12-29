package aws

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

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
			made, err := aws.Ask(ctx, r.API.CreateVolume, &ec2.CreateVolumeInput{AvailabilityZone: &st.Zone, Size: new(int32(v.SizeGb)), VolumeType: types.VolumeTypeGp3,
				ClientToken: new(token(op, v.Role)), TagSpecifications: tagged(types.ResourceTypeVolume, v.Name, op.Labels(v.Role, v.Labels), false)})
			if err != nil {
				return nil, err
			}
			return fresh(made.VolumeId, r, v.Name)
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
	err := aws.Tell(ctx, a.in(op.State.Region).API.AttachVolume, &ec2.AttachVolumeInput{VolumeId: &made.ID, InstanceId: &server.ID,
		Device: new("/dev/sd" + string(letters[op.State.Volume]))})
	return early(op, steps.Go("volume-ready"), already(err, "VolumeInUse"), server, made)
}

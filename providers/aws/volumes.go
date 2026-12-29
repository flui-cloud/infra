package aws

import (
	"context"
	"net/url"
	"strconv"
	"strings"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// device is the path Linux keeps for a volume, whatever order the disks come
// up in. The name AWS asks for when joining it is not the one Linux uses.
func device(volume string) string {
	return "/dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_" + strings.ReplaceAll(volume, "-", "")
}

func volumeResource(v aws.Volume, region string) *contract.Resource {
	return resource(contract.TypeVolume, v.ID, region, v.Tags, v.Created)
}

func toVolume(v aws.Volume) contract.Volume {
	made := v.Created
	out := contract.Volume{Ref: contract.Ref{ID: v.ID, Location: regionOf(v.Zone)}, Name: v.Tags.Map()[nameTag], SizeGb: v.Size, Labels: labels(v.Tags), CreatedAt: &made}
	if len(v.Attached) > 0 {
		out.Server, out.Device = v.Attached[0].Instance, device(v.ID)
	}
	return out
}

func listVolumes(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.VolumesResult, error) {
	found, err := inAll(ctx, c, func(ctx context.Context, r aws.EC2Region) ([]aws.Volume, error) {
		return r.Volumes(ctx, aws.Tagged(p.Labels)...)
	})
	out := contract.VolumesResult{Volumes: []contract.Volume{}}
	for _, v := range found {
		out.Volumes = append(out.Volumes, toVolume(v))
	}
	return out, err
}

func volume(ctx context.Context, r aws.EC2Region, id string) (aws.Volume, error) {
	return aws.Only(r.Volumes(ctx, aws.Where("volume-id", id)))
}

func getVolume(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Volume, error) {
	a, err := open(c)
	if err != nil {
		return contract.Volume{}, err
	}
	v, r, err := where(ctx, a, p.Ref, volume)
	if err != nil {
		return contract.Volume{}, err
	}
	if r.Name == "" {
		return contract.Volume{}, missing("volume")
	}
	return toVolume(v), nil
}

// onVolume runs one step with the volume. gone is the answer when it is not
// there.
func onVolume[P any](ref func(P) contract.Ref, gone func() (steps.Next, error),
	do func(ctx context.Context, r aws.EC2Region, v aws.Volume, op *steps.Op[P, none]) (steps.Next, error)) action[P, none] {
	return func(ctx context.Context, a account, op *steps.Op[P, none]) (steps.Next, error) {
		v, r, err := where(ctx, a, ref(op.Params), volume)
		if err != nil {
			return steps.Next{}, err
		}
		if r.Name == "" {
			return gone()
		}
		return do(ctx, r, v, op)
	}
}

func absent(what string) func() (steps.Next, error) {
	return func() (steps.Next, error) { return steps.Next{}, missing(what) }
}

func finished() (steps.Next, error) { return steps.Finish(nil), nil }

func grown(p contract.ExpandVolumeParams) contract.Ref { return p.Ref }
func itself(p contract.RefParams) contract.Ref         { return p.Ref }

var expandVolume = flow("grow", map[string]action[contract.ExpandVolumeParams, none]{
	"grow": onVolume(grown, absent("volume"), func(ctx context.Context, r aws.EC2Region, v aws.Volume, op *steps.Op[contract.ExpandVolumeParams, none]) (steps.Next, error) {
		if v.Size < op.Params.SizeGb {
			err := r.Do(ctx, "ModifyVolume", url.Values{"VolumeId": {v.ID}, "Size": {strconv.Itoa(op.Params.SizeGb)}}, nil)
			// Asked already, by a try whose answer was lost.
			if err = already(err, "IncorrectModificationState"); err != nil {
				if code(err) == "VolumeModificationRateExceeded" {
					err = protocol.Errorf(protocol.Conflict, "AWS lets a volume change size again only some hours after the last time.")
				}
				return steps.Next{}, err
			}
		}
		return steps.Go("wait"), nil
	}),
	"wait": onVolume(grown, absent("volume"), func(_ context.Context, _ aws.EC2Region, v aws.Volume, op *steps.Op[contract.ExpandVolumeParams, none]) (steps.Next, error) {
		if v.Size < op.Params.SizeGb {
			return waiting("Growing the volume", "The volume did not grow in time."), nil
		}
		return steps.Finish(toVolume(v)), nil
	}),
})

// release takes a volume off its server. It says whether it is free.
func release(ctx context.Context, r aws.EC2Region, v aws.Volume) (bool, error) {
	if v.State == "available" || v.State == "error" {
		return true, nil
	}
	for _, at := range v.Attached {
		if at.State == "attached" || at.State == "busy" {
			err := r.Do(ctx, "DetachVolume", url.Values{"VolumeId": {v.ID}, "InstanceId": {at.Instance}}, nil)
			return false, module.Gone(already(err, "IncorrectState"))
		}
	}
	return false, nil
}

var detachVolume = flow("do", map[string]action[contract.RefParams, none]{
	"do": onVolume(itself, finished, func(ctx context.Context, r aws.EC2Region, v aws.Volume, _ *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		free, err := release(ctx, r, v)
		if err != nil || free {
			return steps.Finish(toVolume(v)), err
		}
		return waiting("Taking the volume off its server", "The volume is still in use."), nil
	}),
})

// deleteVolume refuses a volume in use: taking it off its server is a choice
// of whoever asked.
var deleteVolume = flow("do", map[string]action[contract.RefParams, none]{
	"do": onVolume(itself, finished, func(ctx context.Context, r aws.EC2Region, v aws.Volume, _ *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		if v.State == "in-use" {
			return steps.Next{}, protocol.Errorf(protocol.Conflict, "The volume is still in use by a server.")
		}
		if v.State == "available" || v.State == "error" {
			if err := module.Gone(r.Do(ctx, "DeleteVolume", url.Values{"VolumeId": {v.ID}}, nil)); err != nil {
				return steps.Next{}, err
			}
		}
		return waiting("Deleting the volume", "The volume was not deleted in time."), nil
	}),
})

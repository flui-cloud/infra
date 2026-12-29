package ovh

import (
	"context"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// inUse is the word for a volume that is joined to a server.
const inUse = "in-use"

// madeAt reads the volume service's times, which carry no zone and are UTC.
func madeAt(v openstack.Volume) *time.Time {
	for _, shape := range []string{time.RFC3339, "2006-01-02T15:04:05.999999"} {
		if t, err := time.Parse(shape, v.CreatedAt); err == nil {
			t = t.UTC()
			return &t
		}
	}
	return nil
}

func volumeResource(v openstack.Volume, region string) *contract.Resource {
	r := &contract.Resource{Ref: contract.Ref{ID: v.ID, Location: region}, Type: contract.TypeVolume, Name: v.Name,
		Role: v.Metadata[contract.LabelRole], Key: v.Metadata[contract.LabelKey]}
	if at := madeAt(v); at != nil {
		r.CreatedAt = *at
	}
	return r
}

func toVolume(v openstack.Volume, region string) contract.Volume {
	out := contract.Volume{Ref: contract.Ref{ID: v.ID, Location: region}, Name: v.Name, SizeGb: v.SizeGb, Labels: labels(v.Metadata), CreatedAt: madeAt(v)}
	if len(v.Attachments) > 0 {
		out.Server, out.Device = v.Attachments[0].ServerID, v.Attachments[0].Device
	}
	return out
}

func listVolumes(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.VolumesResult, error) {
	out := contract.VolumesResult{Volumes: []contract.Volume{}}
	s, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	regions := s.Regions(openstack.BlockStorage)
	found, err := module.Everywhere(ctx, regions, s.Volumes)
	if err != nil {
		return out, err
	}
	for i, region := range regions {
		for _, v := range found[i] {
			if module.Has(v.Metadata, p.Labels) {
				out.Volumes = append(out.Volumes, toVolume(v, region))
			}
		}
	}
	return out, nil
}

func whereIsVolume(ctx context.Context, s *openstack.Session, ref contract.Ref) (openstack.Volume, string, error) {
	region, id := module.Split(ref)
	return module.Locate(ctx, module.Search(s.Regions(openstack.BlockStorage), region), func(ctx context.Context, region string) (openstack.Volume, error) {
		return s.Volume(ctx, region, id)
	})
}

func getVolume(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Volume, error) {
	s, err := open(ctx, c)
	if err != nil {
		return contract.Volume{}, err
	}
	v, region, err := whereIsVolume(ctx, s, p.Ref)
	if err == nil && region == "" {
		err = missing("volume")
	}
	return toVolume(v, region), err
}

type none struct{}

var expandVolume = flow("grow", map[string]action[contract.ExpandVolumeParams, none]{
	"grow": func(ctx context.Context, s *openstack.Session, op *steps.Op[contract.ExpandVolumeParams, none]) (steps.Next, error) {
		v, region, err := whereIsVolume(ctx, s, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if region == "" {
			return steps.Next{}, missing("volume")
		}
		if v.SizeGb < op.Params.SizeGb && v.Status != "extending" {
			if err := s.ExtendVolume(ctx, region, v.ID, op.Params.SizeGb, v.Status == inUse); err != nil {
				return steps.Next{}, err
			}
		}
		return steps.Go("wait"), nil
	},
	"wait": func(ctx context.Context, s *openstack.Session, op *steps.Op[contract.ExpandVolumeParams, none]) (steps.Next, error) {
		v, region, err := whereIsVolume(ctx, s, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if region == "" {
			return steps.Next{}, missing("volume")
		}
		if v.Status == "error_extending" {
			return steps.Next{}, protocol.Errorf(protocol.InvalidRequest, "OVHcloud could not grow the volume.").From("status", v.Status)
		}
		if v.SizeGb < op.Params.SizeGb || v.Status == "extending" {
			return steps.Wait(pace, patient, "Growing the volume", tooSlow("The volume did not grow in time.")), nil
		}
		return steps.Finish(toVolume(v, region)), nil
	},
})

// release takes a volume off its servers. It says whether it is free.
func release(ctx context.Context, s *openstack.Session, region string, v openstack.Volume) (bool, error) {
	switch {
	case v.Status == "available" || strings.HasPrefix(v.Status, "error"):
		return true, nil
	case v.Status == inUse:
		for _, a := range v.Attachments {
			if err := s.DetachVolume(ctx, region, a.ServerID, v.ID); err != nil && !protocol.Is(err, protocol.NotFound) {
				return false, err
			}
		}
	}
	return false, nil
}

var detachVolume = flow("do", map[string]action[contract.RefParams, none]{
	"do": func(ctx context.Context, s *openstack.Session, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		v, region, err := whereIsVolume(ctx, s, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if region == "" {
			return steps.Finish(nil), nil
		}
		free, err := release(ctx, s, region, v)
		if err != nil || free {
			return steps.Finish(toVolume(v, region)), err
		}
		return steps.Wait(pace, patient, "Taking the volume off its server", tooSlow("The volume is still in use.")), nil
	},
})

// deleteVolume refuses a volume in use: taking it off its server is a choice
// of whoever asked.
var deleteVolume = flow("do", map[string]action[contract.RefParams, none]{
	"do": func(ctx context.Context, s *openstack.Session, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		v, region, err := whereIsVolume(ctx, s, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if region == "" {
			return steps.Finish(nil), nil
		}
		if v.Status == inUse {
			return steps.Next{}, protocol.Errorf(protocol.Conflict, "The volume is still in use by a server.")
		}
		if v.Status == "available" || strings.HasPrefix(v.Status, "error") {
			if err := s.DeleteVolume(ctx, region, v.ID); err != nil && !protocol.Is(err, protocol.NotFound) {
				return steps.Next{}, err
			}
		}
		return steps.Wait(pace, patient, "Deleting the volume", tooSlow("The volume was not deleted in time.")), nil
	},
})

package openstack

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// joined is the word for a volume that is on a server.
const joined = "in-use"

var tooOld = regexp.MustCompile(`(?i)version \S+ is not supported`)

func failed(v cloud.Volume) bool { return strings.HasPrefix(v.Status, "error") }

// isRoot says whether a volume is the system of a server and not one for data.
func isRoot(v cloud.Volume) bool {
	return v.Metadata[contract.LabelRole] == rootRole && v.Metadata[contract.LabelManagedBy] == contract.ManagedByFlui
}

func toVolume(v cloud.Volume, region string) contract.Volume {
	out := contract.Volume{Ref: contract.Ref{ID: v.ID, Location: region}, Name: v.Name, SizeGb: v.Size, Labels: labels(v.Metadata), CreatedAt: cloud.When(v.CreatedAt)}
	if len(v.Attachments) > 0 {
		out.Server, out.Device = v.Attachments[0].ServerID, v.Attachments[0].Device
	}
	return out
}

func listVolumes(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.VolumesResult, error) {
	out := contract.VolumesResult{Volumes: []contract.Volume{}}
	a, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	regions := a.Regions(cloud.BlockStorage)
	found, err := module.Everywhere(ctx, regions, a.Volumes)
	if err != nil {
		return out, err
	}
	for i, region := range regions {
		for _, v := range found[i] {
			if !isRoot(v) && module.Has(v.Metadata, p.Labels) {
				out.Volumes = append(out.Volumes, toVolume(v, region))
			}
		}
	}
	return out, nil
}

// whereIsVolume finds a volume and its region. Without a region, it is nowhere.
func (a *account) whereIsVolume(ctx context.Context, ref contract.Ref) (cloud.Volume, string, error) {
	region, id := module.Split(ref)
	return module.Locate(ctx, module.Search(a.Regions(cloud.BlockStorage), region), func(ctx context.Context, region string) (cloud.Volume, error) {
		return a.Volume(ctx, region, id)
	})
}

// data is a volume for data: the system of a server is not one.
func (a *account) data(ctx context.Context, ref contract.Ref) (cloud.Volume, string, error) {
	v, region, err := a.whereIsVolume(ctx, ref)
	if isRoot(v) {
		return cloud.Volume{}, "", protocol.Errorf(protocol.InvalidRequest, "This is the disk of a server. It goes with the server.")
	}
	return v, region, err
}

func (a *account) theVolume(ctx context.Context, ref contract.Ref) (cloud.Volume, string, error) {
	v, region, err := a.data(ctx, ref)
	if err == nil && region == "" {
		err = missing("volume")
	}
	return v, region, err
}

func getVolume(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Volume, error) {
	a, err := open(ctx, c)
	if err != nil {
		return contract.Volume{}, err
	}
	v, region, err := a.theVolume(ctx, p.Ref)
	return toVolume(v, region), err
}

var expandVolume = flow("grow", map[string]action[contract.ExpandVolumeParams, none]{
	"grow": func(ctx context.Context, a *account, op *steps.Op[contract.ExpandVolumeParams, none]) (steps.Next, error) {
		v, region, err := a.theVolume(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if v.Size < op.Params.SizeGb && v.Status != "extending" {
			err := a.ExtendVolume(ctx, region, v.ID, op.Params.SizeGb, v.Status == joined)
			if v.Status == joined && offlineOnly(err) {
				return steps.Next{}, protocol.Errorf(protocol.NotSupported, "This cloud cannot enlarge a disk in use. Turn the server off, detach the disk, then try again.")
			}
			if err != nil {
				return steps.Next{}, err
			}
		}
		return steps.Go("wait"), nil
	},
	"wait": func(ctx context.Context, a *account, op *steps.Op[contract.ExpandVolumeParams, none]) (steps.Next, error) {
		v, region, err := a.theVolume(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if v.Status == "error_extending" {
			return steps.Next{}, protocol.Errorf(protocol.InvalidRequest, "The cloud could not grow the volume.").From("status", v.Status)
		}
		if v.Size < op.Params.SizeGb || v.Status == "extending" {
			return steps.Wait(pace, patient, "Growing the volume", tooSlow("The volume did not grow in time.")), nil
		}
		return steps.Finish(toVolume(v, region)), nil
	},
})

// offlineOnly is a refusal that is about the volume being in use, or a service
// too old to do it. A limit or a cut connection is neither.
func offlineOnly(err error) bool {
	return protocol.Is(err, protocol.InvalidRequest) || says(err, tooOld)
}

// release takes a volume off its servers. It says whether it is free.
func (a *account) release(ctx context.Context, region string, v cloud.Volume) (bool, error) {
	switch {
	case v.Status == "available" || failed(v):
		return true, nil
	case v.Status == joined:
		if isRoot(v) {
			return false, a.orphan(ctx, region, v)
		}
		for _, at := range v.Attachments {
			if err := module.Gone(a.DetachVolume(ctx, region, at.ServerID, v.ID)); err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

// orphan is for the system of a server, which goes by itself a moment after it.
func (a *account) orphan(ctx context.Context, region string, v cloud.Volume) error {
	for _, at := range v.Attachments {
		o, err := a.Server(ctx, region, at.ServerID)
		if err != nil {
			return module.Gone(err)
		}
		if status(o) != contract.ServerDeleting {
			return protocol.Errorf(protocol.Conflict, "The disk %s is the system of a server that is still there. Delete the server first.", v.Name)
		}
	}
	return nil
}

var detachVolume = flow("do", map[string]action[contract.RefParams, none]{
	"do": func(ctx context.Context, a *account, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		v, region, err := a.data(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if region == "" {
			return steps.Finish(nil), nil
		}
		free, err := a.release(ctx, region, v)
		if err != nil || free {
			return steps.Finish(toVolume(v, region)), err
		}
		return steps.Wait(pace, patient, "Taking the volume off its server", tooSlow("The volume is still in use.")), nil
	},
})

// deleteVolume refuses a volume in use: taking it off its server is a choice
// of whoever asked.
var deleteVolume = flow("do", map[string]action[contract.RefParams, none]{
	"do": func(ctx context.Context, a *account, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		v, region, err := a.data(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if region == "" {
			return steps.Finish(nil), nil
		}
		if v.Status == joined {
			return steps.Next{}, protocol.Errorf(protocol.Conflict, "The volume is still in use by a server.")
		}
		if v.Status == "available" || failed(v) {
			if err := module.Gone(a.DeleteVolume(ctx, region, v.ID)); err != nil {
				return steps.Next{}, err
			}
		}
		return steps.Wait(pace, patient, "Deleting the volume", tooSlow("The volume was not deleted in time.")), nil
	},
})

func (a *account) findVolume(ctx context.Context, region string, want contract.Labels, name string) (*contract.Resource, error) {
	all, err := a.Volumes(ctx, region)
	if err != nil {
		return nil, err
	}
	return pick(all, want, name, region, ofVolume)
}

// storageZone is the zone to make a volume in: the server's, where the storage
// has one of that name, and otherwise the cloud's own choice.
func (a *account) storageZone(ctx context.Context, region, server string) (string, error) {
	if server == "" {
		return "", nil
	}
	all, err := a.StorageZones(ctx, region)
	if err != nil {
		return "", optional(err)
	}
	if slices.Contains(all, server) {
		return server, nil
	}
	return "", nil
}

// rootsOf are the volumes a server started from.
func (a *account) rootsOf(ctx context.Context, region string, o cloud.Server) ([]string, error) {
	out := []string{}
	if len(o.Image) > 0 || !a.disks(region) {
		return out, nil
	}
	for _, at := range o.AttachedVolumes {
		v, err := a.Volume(ctx, region, at.ID)
		if protocol.Is(err, protocol.NotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if isRoot(v) {
			out = append(out, v.ID)
		}
	}
	return out, nil
}

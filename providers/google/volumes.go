package google

import (
	"cmp"
	"context"
	"regexp"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// smallest is what the ordinary disks start from.
const smallest = 10

// newer are the families that take only the newer kind of disk.
var newer = regexp.MustCompile(`^(c4|c4a|c4d|n4|n4a|n4d)-`)

// diskFor is the kind of disk that suits a machine. A disk of one kind cannot
// go to a machine that wants the other.
func diskFor(machine string) string {
	if newer.MatchString(machine) {
		return "hyperdisk-balanced"
	}
	return "pd-balanced"
}

// device is the path Linux keeps for a disk, whatever order they come up in.
func device(name string) string { return "/dev/disk/by-id/google-" + name }

// data are the disks that are not the first one of a server.
func data(all []*compute.Disk) []*compute.Disk {
	out := []*compute.Disk{}
	for _, d := range all {
		if d.SourceImage == "" {
			out = append(out, d)
		}
	}
	return out
}

func toVolume(d *compute.Disk, servers map[string]string) contract.Volume {
	t := ofDisk(d)
	out := contract.Volume{Ref: t.ref(), Name: t.title, SizeGb: int(d.SizeGb), Server: holder(d.Users, servers), Labels: t.shown(), CreatedAt: &t.made}
	if out.Server != "" {
		out.Device = device(d.Name)
	}
	return out
}

func listVolumes(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.VolumesResult, error) {
	out := contract.VolumesResult{Volumes: []contract.Volume{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	var all []*compute.Disk
	var servers []*compute.Instance
	err = module.Together(ctx, module.Into(&all, a.disks), module.Into(&servers, a.servers))
	for _, d := range data(all) {
		if err == nil && ofDisk(d).carries(p.Labels) {
			out.Volumes = append(out.Volumes, toVolume(d, serversAt(servers)))
		}
	}
	return out, err
}

func (a account) fullVolume(ctx context.Context, d *compute.Disk) (contract.Volume, error) {
	if len(d.Users) == 0 {
		return toVolume(d, nil), nil
	}
	servers, err := a.servers(ctx)
	return toVolume(d, serversAt(servers)), err
}

func getVolume(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Volume, error) {
	a, err := open(c)
	if err != nil {
		return contract.Volume{}, err
	}
	d, err := byID(ctx, p.Ref, "volume", a.disks, ofDisk)
	if err != nil {
		return contract.Volume{}, err
	}
	return a.fullVolume(ctx, d)
}

var expandVolume = one(func(ctx context.Context, a account, op *steps.Op[contract.ExpandVolumeParams, state]) (steps.Next, error) {
	d, err := byID(ctx, op.Params.Ref, "volume", a.disks, ofDisk)
	if err != nil {
		return steps.Next{}, err
	}
	if int(d.SizeGb) >= op.Params.SizeGb {
		out, err := a.fullVolume(ctx, d)
		return steps.Finish(out), err
	}
	return working(op, "Growing the volume"), op.State.begun(a.Disks.Resize(a.project, last(d.Zone), digits(d.Id),
		&compute.DisksResizeRequest{SizeGb: int64(op.Params.SizeGb)}).Context(ctx).Do())
})

// release takes a disk off its servers. It says whether it was free already.
func (a account) release(ctx context.Context, s *state, d *compute.Disk) (bool, error) {
	if len(d.Users) == 0 {
		return true, nil
	}
	for _, u := range d.Users {
		i, err := a.Instances.Get(a.project, last(d.Zone), last(u)).Context(ctx).Do()
		if err := said(err); protocol.Is(err, protocol.NotFound) {
			continue
		} else if err != nil {
			return false, err
		}
		for _, joined := range i.Disks {
			if path(joined.Source) != path(d.SelfLink) {
				continue
			}
			err := going(s, func() (*compute.Operation, error) {
				return a.Instances.DetachDisk(a.project, last(i.Zone), digits(i.Id), cmp.Or(joined.DeviceName, d.Name)).Context(ctx).Do()
			})
			if err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

func (a account) dropDisk(ctx context.Context, s *state, d *compute.Disk) error {
	return going(s, func() (*compute.Operation, error) {
		return a.Disks.Delete(a.project, last(d.Zone), digits(d.Id)).Context(ctx).Do()
	})
}

var detachVolume = one(func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
	d, err := byID(ctx, op.Params.Ref, "volume", a.disks, ofDisk)
	if protocol.Is(err, protocol.NotFound) {
		return steps.Finish(nil), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	free, err := a.release(ctx, &op.State, d)
	if err != nil || free {
		return steps.Finish(toVolume(d, nil)), err
	}
	return working(op, "Taking the volume off its server"), nil
})

// deleteVolume refuses a volume in use: taking it off its server is a choice
// of whoever asked.
var deleteVolume = one(func(ctx context.Context, a account, op *steps.Op[contract.RefParams, state]) (steps.Next, error) {
	d, err := byID(ctx, op.Params.Ref, "volume", a.disks, ofDisk)
	if protocol.Is(err, protocol.NotFound) {
		return steps.Finish(nil), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	if len(d.Users) > 0 {
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "The volume is still in use by a server.")
	}
	return working(op, "Deleting the volume"), a.dropDisk(ctx, &op.State, d)
})

package vultr

import (
	"context"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// device is the path Linux keeps for a volume, whatever order the disks come
// up in.
func device(mount string) string {
	if mount == "" {
		return ""
	}
	return "/dev/disk/by-id/virtio-" + mount
}

func (a account) blocks(ctx context.Context) ([]govultr.BlockStorage, error) {
	return every(ctx, a.BlockStorage.List)
}

func (a account) block(ctx context.Context, id string) (*govultr.BlockStorage, error) {
	return one(ctx, id, "volume", a.BlockStorage.Get)
}

func toVolume(b *govultr.BlockStorage) contract.Volume {
	name, labels := marked(b.Label)
	out := contract.Volume{Ref: at(b.ID, b.Region), Name: name, SizeGb: b.SizeGB, Server: b.AttachedToInstance, Labels: labels, CreatedAt: moment(b.DateCreated)}
	if out.Server != "" {
		out.Device = device(b.MountID)
	}
	return out
}

func listVolumes(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.VolumesResult, error) {
	out := contract.VolumesResult{Volumes: []contract.Volume{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := a.blocks(ctx)
	for _, b := range found {
		if v := toVolume(&b); module.Has(v.Labels, p.Labels) {
			out.Volumes = append(out.Volumes, v)
		}
	}
	return out, err
}

func getVolume(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Volume, error) {
	a, err := open(c)
	if err != nil {
		return contract.Volume{}, err
	}
	_, id := module.Split(p.Ref)
	b, err := a.block(ctx, id)
	if err != nil {
		return contract.Volume{}, err
	}
	return toVolume(b), nil
}

// attach joins a volume to a running server without restarting it.
func (a account) attach(ctx context.Context, volume, server string) error {
	return told(ctx, func(ctx context.Context) error {
		return a.BlockStorage.Attach(ctx, volume, &govultr.BlockStorageAttach{InstanceID: server, Live: new(true)})
	})
}

func (a account) release(ctx context.Context, volume string) error {
	return told(ctx, func(ctx context.Context) error {
		return a.BlockStorage.Detach(ctx, volume, &govultr.BlockStorageDetach{Live: new(true)})
	})
}

type growing = steps.Op[contract.ExpandVolumeParams, none]

var expandVolume = flow("grow", map[string]action[contract.ExpandVolumeParams, none]{
	"grow": func(ctx context.Context, a account, op *growing) (steps.Next, error) {
		_, id := module.Split(op.Params.Ref)
		b, err := a.block(ctx, id)
		if err != nil {
			return steps.Next{}, err
		}
		if b.SizeGB < op.Params.SizeGb {
			err = told(ctx, func(ctx context.Context) error {
				return a.BlockStorage.Update(ctx, id, &govultr.BlockStorageUpdate{SizeGB: op.Params.SizeGb})
			})
		}
		return steps.Go("wait"), err
	},
	"wait": func(ctx context.Context, a account, op *growing) (steps.Next, error) {
		_, id := module.Split(op.Params.Ref)
		b, err := a.block(ctx, id)
		if err != nil {
			return steps.Next{}, err
		}
		if b.SizeGB < op.Params.SizeGb || b.Status != "active" {
			return waiting("Growing the volume", "The volume did not grow in time."), nil
		}
		return steps.Finish(toVolume(b)), nil
	},
})

var detachVolume = flow("do", map[string]action[contract.RefParams, none]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		const progress = "Taking the volume off its server"
		_, id := module.Split(op.Params.Ref)
		b, err := a.block(ctx, id)
		if protocol.Is(err, protocol.NotFound) {
			return steps.Finish(nil), nil
		}
		if err != nil {
			return steps.Next{}, err
		}
		if b.AttachedToInstance == "" {
			return steps.Finish(toVolume(b)), nil
		}
		err = a.release(ctx, id)
		if next, stuck := stubborn(err, progress); stuck {
			return next, nil
		}
		return waiting(progress, "The volume is still in use."), err
	},
})

// deleteVolume refuses a volume in use: taking it off its server is a choice
// of whoever asked.
var deleteVolume = deleting(volumeKind, "volume", func(ctx context.Context, a account, t thing) error {
	b, err := a.block(ctx, t.ID)
	if err == nil && b.AttachedToInstance != "" {
		return protocol.Errorf(protocol.Conflict, "The volume is still in use by a server.")
	}
	return module.Gone(err)
})

package proxmox

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// volumes are the disks of a server but the first. In Proxmox a disk belongs to
// its server and goes with it.
func (s server) volumes() []contract.Volume {
	out := []contract.Volume{}
	for _, d := range s.drives() {
		_, i, _ := strings.Cut(strings.TrimPrefix(d.ID, s.id()), ":")
		n, _ := strconv.Atoi(i)
		of := s.Volumes[n-1]
		labels := contract.Labels{contract.LabelRole: of.Role}
		for _, all := range []contract.Labels{s.Labels, of.Labels, {contract.LabelRole: of.Role}} {
			for k, v := range all {
				labels[k] = v
			}
		}
		out = append(out, contract.Volume{Ref: d.Ref, Name: of.Name, SizeGb: d.SizeGb, Server: s.id(), Device: d.Device, Labels: labels, CreatedAt: made(s.config)})
	}
	return out
}

func listVolumes(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.VolumesResult, error) {
	out := contract.VolumesResult{Volumes: []contract.Volume{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	all, err := a.ours(ctx)
	for _, s := range all {
		for _, v := range s.volumes() {
			if err == nil && module.Has(v.Labels, p.Labels) {
				out.Volumes = append(out.Volumes, v)
			}
		}
	}
	return out, err
}

// volume is one with the server it is in.
func (a account) volume(ctx context.Context, ref contract.Ref) (contract.Volume, server, error) {
	none := protocol.Errorf(protocol.NotFound, "Proxmox has no such volume.")
	at := strings.LastIndex(ref.ID, ":")
	if at < 0 {
		return contract.Volume{}, server{}, none
	}
	s, err := a.server(ctx, contract.Ref{ID: ref.ID[:at]})
	if err != nil {
		return contract.Volume{}, s, err
	}
	for _, v := range s.volumes() {
		if v.ID == ref.ID {
			return v, s, nil
		}
	}
	return contract.Volume{}, s, none
}

func getVolume(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Volume, error) {
	a, err := open(c)
	if err != nil {
		return contract.Volume{}, err
	}
	v, _, err := a.volume(ctx, p.Ref)
	return v, err
}

var expandVolume = flow("do", map[string]action[contract.ExpandVolumeParams]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.ExpandVolumeParams, state]) (steps.Next, error) {
		const doing = "Enlarging the volume"
		v, s, err := a.volume(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		asked := op.State.Task != ""
		still, err := calm(ctx, a, op, s)
		if err != nil || !still {
			return waiting(doing), err
		}
		if asked {
			// What was asked for may have ended after the volume was read.
			if v, s, err = a.volume(ctx, op.Params.Ref); err != nil {
				return steps.Next{}, err
			}
		}
		switch want := op.Params.SizeGb; {
		case v.SizeGb == want:
			return steps.Finish(v), nil
		case v.SizeGb > want:
			return steps.Next{}, protocol.Invalid("sizeGb", "The volume is %d GB already, and it cannot be made smaller.", v.SizeGb)
		}
		number := strings.TrimPrefix(v.ID, s.id()+":")
		return asking(ctx, a, op, http.MethodPut, s.path()+"/resize", url.Values{"disk": {"scsi" + number}, "size": {text(op.Params.SizeGb) + "G"}}, doing)
	},
})

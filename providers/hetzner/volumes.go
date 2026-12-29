package hetzner

import (
	"context"
	"io"
	"net/http"
	"strconv"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// volume knows its server also when Hetzner says it only in the field that is
// replacing the old one, which the library does not read yet.
type volume struct {
	*hcloud.Volume
	server int64
}

type rawVolume struct {
	schema.Volume
	Assignee *struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"assignee"`
}

func (r rawVolume) read() volume {
	v := volume{Volume: hcloud.VolumeFromSchema(r.Volume)}
	switch {
	case r.Assignee != nil && r.Assignee.Type == "server":
		v.server = r.Assignee.ID
	case v.Server != nil:
		v.server = v.Server.ID
	}
	return v
}

func ask(ctx context.Context, h *hcloud.Client, path string, out any) (*hcloud.Response, error) {
	req, err := h.NewRequest(ctx, http.MethodGet, path, io.Reader(nil))
	if err != nil {
		return nil, err
	}
	return h.Do(req, out)
}

func allVolumes(ctx context.Context, h *hcloud.Client, labels contract.Labels) ([]volume, error) {
	out, opts := []volume{}, chosen(labels)
	for opts.Page = 1; opts.Page > 0; {
		var page struct {
			Volumes []rawVolume `json:"volumes"`
		}
		res, err := ask(ctx, h, "/volumes?"+opts.Values().Encode(), &page)
		if err != nil {
			return nil, refusal(ctx, err)
		}
		for _, r := range page.Volumes {
			out = append(out, r.read())
		}
		opts.Page = 0
		if p := res.Meta.Pagination; p != nil {
			opts.Page = p.NextPage
		}
	}
	return out, nil
}

func (v volume) said() contract.Volume {
	out := contract.Volume{Ref: contract.Ref{ID: id(v.ID), Location: place(v.Location)}, Name: v.Name, SizeGb: v.Size, Device: v.LinuxDevice,
		Labels: labels(v.Labels), CreatedAt: moment(v.Created)}
	if v.server != 0 {
		out.Server = id(v.server)
	}
	return out
}

func listVolumes(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.VolumesResult, error) {
	out := contract.VolumesResult{Volumes: []contract.Volume{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := allVolumes(ctx, h, p.Labels)
	for _, v := range found {
		out.Volumes = append(out.Volumes, v.said())
	}
	return out, err
}

func getVolume(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Volume, error) {
	h, err := open(c)
	if err != nil {
		return contract.Volume{}, err
	}
	v, err := one(ctx, p.Ref, func(ctx context.Context, n int64) (*volume, *hcloud.Response, error) {
		var page struct {
			Volume rawVolume `json:"volume"`
		}
		res, err := ask(ctx, h, "/volumes/"+strconv.FormatInt(n, 10), &page)
		if err != nil {
			return nil, res, err
		}
		found := page.Volume.read()
		return &found, res, nil
	})
	if err != nil {
		return contract.Volume{}, err
	}
	return v.said(), nil
}

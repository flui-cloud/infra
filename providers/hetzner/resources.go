package hetzner

import (
	"context"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

func findResources(ctx context.Context, c *protocol.Connection, p contract.FindParams) (contract.FindResult, error) {
	out := contract.FindResult{Resources: []contract.Resource{}}
	if p.Installation == "" {
		return out, protocol.Invalid("installation", "Say which installation of Flui to look for.")
	}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	// The key is compared here: it holds signs Hetzner does not take in a
	// label, so it is saved in another form.
	labels := contract.Labels{contract.LabelInstallation: p.Installation}
	for _, look := range []func(context.Context, *hcloud.Client, contract.Labels) ([]contract.Resource, error){
		of(contract.TypeServer, allServers, func(s *hcloud.Server) thing { return thing{s.ID, s.Name, place(s.Location), s.Labels, s.Created} }),
		of(contract.TypeVolume, allVolumes, func(v volume) thing { return thing{v.ID, v.Name, place(v.Location), v.Labels, v.Created} }),
		of(contract.TypeFirewall, allFirewalls, func(f *hcloud.Firewall) thing { return thing{f.ID, f.Name, "", f.Labels, f.Created} }),
		of(contract.TypeNetwork, allNetworks, func(n *hcloud.Network) thing { return thing{n.ID, n.Name, "", n.Labels, n.Created} }),
		of(contract.TypeSSHKey, allKeys, func(k *hcloud.SSHKey) thing { return thing{k.ID, k.Name, "", k.Labels, k.Created} }),
	} {
		found, err := look(ctx, h, labels)
		if err != nil {
			return out, err
		}
		for _, r := range found {
			if p.Key == "" || r.Key == p.Key {
				out.Resources = append(out.Resources, r)
			}
		}
	}
	return out, nil
}

type thing struct {
	id             int64
	name, location string
	labels         map[string]string
	created        time.Time
}

func of[T any](kind contract.ResourceType, list func(context.Context, *hcloud.Client, contract.Labels) ([]T, error), view func(T) thing) func(context.Context, *hcloud.Client, contract.Labels) ([]contract.Resource, error) {
	return func(ctx context.Context, h *hcloud.Client, labels contract.Labels) ([]contract.Resource, error) {
		found, err := list(ctx, h, labels)
		out := []contract.Resource{}
		for _, one := range found {
			t := view(one)
			out = append(out, contract.Resource{Ref: contract.Ref{ID: id(t.id), Location: t.location}, Type: kind, Role: t.labels[contract.LabelRole],
				Key: t.labels[contract.LabelKey], Name: t.name, CreatedAt: t.created})
		}
		return out, err
	}
}

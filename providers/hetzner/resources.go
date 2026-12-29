package hetzner

import (
	"context"
	"net/url"
	"time"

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
	query := selector(contract.Labels{contract.LabelInstallation: p.Installation})
	for _, look := range []func(context.Context, client, url.Values) ([]contract.Resource, error){
		of(contract.TypeServer, "servers", func(s server) thing { return thing{s.ID, s.Name, s.Location.Name, s.Labels, s.Created} }),
		of(contract.TypeVolume, "volumes", func(v volume) thing { return thing{v.ID, v.Name, v.Location.Name, v.Labels, v.Created} }),
		of(contract.TypeFirewall, "firewalls", func(f firewall) thing { return thing{f.ID, f.Name, "", f.Labels, f.Created} }),
		of(contract.TypeNetwork, "networks", func(n network) thing { return thing{n.ID, n.Name, "", n.Labels, n.Created} }),
		of(contract.TypeSSHKey, "ssh_keys", func(k sshKey) thing { return thing{k.ID, k.Name, "", k.Labels, k.Created} }),
	} {
		found, err := look(ctx, h, query)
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
	labels         contract.Labels
	created        *time.Time
}

func of[T any](kind contract.ResourceType, name string, view func(T) thing) func(context.Context, client, url.Values) ([]contract.Resource, error) {
	return func(ctx context.Context, h client, query url.Values) ([]contract.Resource, error) {
		found, err := all[T](ctx, h, "/"+name, name, query)
		out := []contract.Resource{}
		for _, one := range found {
			t := view(one)
			r := contract.Resource{Ref: contract.Ref{ID: id(t.id), Location: t.location}, Type: kind, Role: t.labels[contract.LabelRole],
				Key: t.labels[contract.LabelKey], Name: t.name}
			if t.created != nil {
				r.CreatedAt = *t.created
			}
			out = append(out, r)
		}
		return out, err
	}
}

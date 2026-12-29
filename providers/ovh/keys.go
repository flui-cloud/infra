package ovh

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// sameKey compares the key itself: what follows it is a comment.
func sameKey(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	return len(x) > 1 && len(y) > 1 && x[0] == y[0] && x[1] == y[1]
}

// ensureIn puts a key in one region and says whether it was missing. OVHcloud
// keeps keys per region and by name.
func ensureIn(ctx context.Context, s *openstack.Session, region, name, publicKey string) (bool, error) {
	if name == "" || len(strings.Fields(publicKey)) < 2 {
		return false, protocol.Invalid("publicKey", "The SSH key needs a name and a public key.")
	}
	there, err := s.KeyPairs(ctx, region)
	if err != nil {
		return false, err
	}
	for _, k := range there {
		if k.Name == name {
			if !sameKey(k.PublicKey, publicKey) {
				return false, protocol.Errorf(protocol.Conflict, "Another SSH key named %q already exists in this OVHcloud project.", name)
			}
			return false, nil
		}
	}
	return true, s.CreateKeyPair(ctx, region, name, publicKey)
}

// signed writes on a key that Flui made it. OVHcloud keeps no labels on keys,
// and what follows a key is free text.
func signed(publicKey string, l contract.Labels) string {
	for _, name := range []string{contract.LabelManagedBy, contract.LabelInstallation} {
		if v := l[name]; v != "" && !strings.ContainsAny(v, " \t\r\n") {
			publicKey = strings.TrimSpace(publicKey) + " " + name + "=" + v
		}
	}
	return publicKey
}

func marks(publicKey string) contract.Labels {
	out := contract.Labels{}
	for i, word := range strings.Fields(publicKey) {
		if name, v, ok := strings.Cut(word, "="); i > 1 && ok && (name == contract.LabelManagedBy || name == contract.LabelInstallation) {
			out[name] = v
		}
	}
	return out
}

func ensureKey(ctx context.Context, c *protocol.Connection, p contract.EnsureSSHKeyParams) (contract.EnsureSSHKeyResult, error) {
	s, err := open(ctx, c)
	if err != nil {
		return contract.EnsureSSHKeyResult{}, err
	}
	made, err := module.Everywhere(ctx, usable(s), func(ctx context.Context, region string) (bool, error) {
		return ensureIn(ctx, s, region, p.Name, signed(p.PublicKey, p.Labels))
	})
	// A key already in one region was there before this call, so it is not
	// Flui's to delete.
	return contract.EnsureSSHKeyResult{Key: contract.SSHKey{Ref: contract.Ref{ID: p.Name}, Name: p.Name, PublicKey: p.PublicKey},
		Created: !slices.Contains(made, false)}, err
}

func listKeys(ctx context.Context, c *protocol.Connection, _ module.None) (contract.SSHKeysResult, error) {
	out := contract.SSHKeysResult{Keys: []contract.SSHKey{}}
	s, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	found, err := module.Everywhere(ctx, s.Regions(openstack.Compute), s.KeyPairs)
	if err != nil {
		return out, err
	}
	for _, k := range slices.Concat(found...) {
		if !slices.ContainsFunc(out.Keys, func(o contract.SSHKey) bool { return o.Name == k.Name }) {
			out.Keys = append(out.Keys, contract.SSHKey{Ref: contract.Ref{ID: k.Name}, Name: k.Name, PublicKey: k.PublicKey, Fingerprint: k.Fingerprint, Labels: marks(k.PublicKey)})
		}
	}
	return out, nil
}

func deleteKey(ctx context.Context, c *protocol.Connection, p contract.RefParams) (module.None, error) {
	s, err := open(ctx, c)
	if err != nil {
		return module.None{}, err
	}
	_, err = module.Everywhere(ctx, s.Regions(openstack.Compute), func(ctx context.Context, region string) (module.None, error) {
		return module.None{}, module.Gone(s.DeleteKeyPair(ctx, region, p.Ref.ID))
	})
	return module.None{}, err
}

// Storage has regions of its own, which cannot be worked out from the ones
// servers run in. Each of these answered a signed request on 2026-09-13.
var storage = []struct{ id, name string }{
	{"gra", "Gravelines"}, {"sbg", "Strasbourg"}, {"rbx", "Roubaix"}, {"eu-west-par", "Paris"}, {"de", "Frankfurt"},
	{"uk", "London"}, {"waw", "Warsaw"}, {"eu-south-mil", "Milan"}, {"bhs", "Beauharnois"}, {"ca-east-tor", "Toronto"},
}

func storageLocations(_ context.Context, c *protocol.Connection, _ module.None) (contract.StorageLocationsResult, error) {
	out := contract.StorageLocationsResult{Locations: []contract.StorageLocation{}}
	template := setting(c, "storageEndpoint", "https://s3.{region}.io.cloud.ovh.net")
	for _, l := range storage {
		out.Locations = append(out.Locations, contract.StorageLocation{ID: l.id, Name: l.name, Endpoint: strings.ReplaceAll(template, "{region}", l.id)})
	}
	return out, nil
}

type storageKey struct {
	Access  string `json:"access"`
	Secret  string `json:"secret"`
	Project string `json:"tenant_id"`
}

// issueKey hands out the project's storage key and makes one only when there
// is none. OVHcloud shows the secret again and lets nothing be written on a
// key, so one a person made cannot be told from Flui's. That is also why there
// is no way to revoke it from here, and why it is not among the resources.
var issueKey = flow("do", map[string]action[contract.IssueKeyParams, none]{
	"do": func(ctx context.Context, s *openstack.Session, _ *steps.Op[contract.IssueKeyParams, none]) (steps.Next, error) {
		path := "/users/" + url.PathEscape(s.UserID()) + "/credentials/OS-EC2"
		var there struct {
			Credentials []storageKey `json:"credentials"`
		}
		if err := s.Identity(ctx, http.MethodGet, path, nil, &there); err != nil {
			return steps.Next{}, err
		}
		usable := slices.DeleteFunc(there.Credentials, func(k storageKey) bool {
			return k.Project != s.ProjectID() || k.Access == "" || k.Secret == ""
		})
		if len(usable) == 0 {
			var made struct {
				Credential storageKey `json:"credential"`
			}
			if err := s.Identity(ctx, http.MethodPost, path, map[string]string{"tenant_id": s.ProjectID()}, &made); err != nil {
				return steps.Next{}, err
			}
			usable = append(usable, made.Credential)
		}
		slices.SortFunc(usable, func(a, b storageKey) int { return strings.Compare(a.Access, b.Access) })
		return steps.Finish(contract.IssuedKey{Ref: contract.Ref{ID: usable[0].Access}, AccessKey: usable[0].Access, SecretKey: usable[0].Secret}), nil
	},
})

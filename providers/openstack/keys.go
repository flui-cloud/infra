package openstack

import (
	"context"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
)

// ensureIn puts a key in one region and says whether it was missing. OpenStack
// keeps keys per region and by name, and per user rather than per project.
func (a *account) ensureIn(ctx context.Context, region, name, publicKey string) (bool, error) {
	if name == "" || len(strings.Fields(publicKey)) < 2 {
		return false, protocol.Invalid("publicKey", "The SSH key needs a name and a public key.")
	}
	there, err := a.KeyPairs(ctx, region)
	if err != nil {
		return false, err
	}
	for _, k := range there {
		if k.Name == name {
			if !module.SameKey(k.PublicKey, publicKey) {
				return false, protocol.Errorf(protocol.Conflict, "This user already has another SSH key named %q in the cloud.", name)
			}
			return false, nil
		}
	}
	return true, a.CreateKeyPair(ctx, region, name, publicKey)
}

func ensureKey(ctx context.Context, c *protocol.Connection, p contract.EnsureSSHKeyParams) (contract.EnsureSSHKeyResult, error) {
	a, err := open(ctx, c)
	if err != nil {
		return contract.EnsureSSHKeyResult{}, err
	}
	made, err := module.Everywhere(ctx, a.usable(), func(ctx context.Context, region string) (bool, error) {
		return a.ensureIn(ctx, region, p.Name, module.Signed(p.PublicKey, p.Labels))
	})
	// A key already in one region was there before this call, so it is not
	// Flui's to delete.
	return contract.EnsureSSHKeyResult{Key: contract.SSHKey{Ref: contract.Ref{ID: p.Name}, Name: p.Name, PublicKey: p.PublicKey},
		Created: !slices.Contains(made, false)}, err
}

func listKeys(ctx context.Context, c *protocol.Connection, _ module.None) (contract.SSHKeysResult, error) {
	out := contract.SSHKeysResult{Keys: []contract.SSHKey{}}
	a, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	found, err := module.Everywhere(ctx, a.Regions(cloud.Compute), a.KeyPairs)
	if err != nil {
		return out, err
	}
	for _, k := range slices.Concat(found...) {
		if !slices.ContainsFunc(out.Keys, func(o contract.SSHKey) bool { return o.Name == k.Name }) {
			out.Keys = append(out.Keys, contract.SSHKey{Ref: contract.Ref{ID: k.Name}, Name: k.Name, PublicKey: k.PublicKey, Fingerprint: k.Fingerprint, Labels: module.Signs(k.PublicKey)})
		}
	}
	return out, nil
}

func deleteKey(ctx context.Context, c *protocol.Connection, p contract.RefParams) (module.None, error) {
	a, err := open(ctx, c)
	if err != nil {
		return module.None{}, err
	}
	_, err = module.Everywhere(ctx, a.Regions(cloud.Compute), func(ctx context.Context, region string) (module.None, error) {
		return module.None{}, module.Gone(a.DeleteKeyPair(ctx, region, p.Ref.ID))
	})
	return module.None{}, err
}

package vultr

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

func toKey(k *govultr.SSHKey) contract.SSHKey {
	return contract.SSHKey{Ref: at(k.ID, ""), Name: k.Name, PublicKey: strings.TrimSpace(k.SSHKey), CreatedAt: moment(k.DateCreated), Labels: module.Signs(k.SSHKey)}
}

func listKeys(ctx context.Context, c *protocol.Connection, _ module.None) (contract.SSHKeysResult, error) {
	out := contract.SSHKeysResult{Keys: []contract.SSHKey{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := every(ctx, a.SSHKey.List)
	for _, k := range found {
		out.Keys = append(out.Keys, toKey(&k))
	}
	return out, err
}

func ensureKey(ctx context.Context, c *protocol.Connection, p contract.EnsureSSHKeyParams) (contract.EnsureSSHKeyResult, error) {
	a, err := open(c)
	if err != nil {
		return contract.EnsureSSHKeyResult{}, err
	}
	return a.ensure(ctx, p.Name, module.Signed(p.PublicKey, p.Labels))
}

// ensuring holds one lock for each name of a key: two servers made together
// would both look, find nothing and make it.
var ensuring sync.Map

// ensure looks first: Vultr takes any number of keys with the same name.
func (a account) ensure(ctx context.Context, name, publicKey string) (contract.EnsureSSHKeyResult, error) {
	var out contract.EnsureSSHKeyResult
	if name == "" || len(strings.Fields(publicKey)) < 2 {
		return out, protocol.Invalid("publicKey", "The SSH key needs a name and a public key.")
	}
	lock, _ := ensuring.LoadOrStore(name, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	there, err := every(ctx, a.SSHKey.List)
	if err != nil {
		return out, err
	}
	taken := false
	for _, k := range there {
		if k.Name != name {
			continue
		}
		if module.SameKey(k.SSHKey, publicKey) {
			out.Key = toKey(&k)
			return out, nil
		}
		taken = true
	}
	if taken {
		return out, protocol.Errorf(protocol.Conflict, "Another SSH key named %q already exists in this Vultr account.", name)
	}
	made, err := asked(ctx, func(ctx context.Context) (*govultr.SSHKey, *http.Response, error) {
		return a.SSHKey.Create(ctx, &govultr.SSHKeyReq{Name: name, SSHKey: publicKey})
	})
	if err != nil {
		return out, err
	}
	out.Key, out.Created = toKey(made), true
	return out, nil
}

func deleteKey(ctx context.Context, c *protocol.Connection, p contract.RefParams) (module.None, error) {
	a, err := open(c)
	if err != nil || !aUUID.MatchString(p.Ref.ID) {
		return module.None{}, err
	}
	return module.None{}, module.Gone(told(ctx, func(ctx context.Context) error { return a.SSHKey.Delete(ctx, p.Ref.ID) }))
}

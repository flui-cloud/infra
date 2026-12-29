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

// sameKey compares the key itself: what follows it is a comment.
func sameKey(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	return len(x) > 1 && len(y) > 1 && x[0] == y[0] && x[1] == y[1]
}

// A key has a name and nothing else, so its labels are not kept.
func toKey(k *govultr.SSHKey) contract.SSHKey {
	return contract.SSHKey{Ref: at(k.ID, ""), Name: k.Name, PublicKey: strings.TrimSpace(k.SSHKey), CreatedAt: moment(k.DateCreated)}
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
	return a.ensure(ctx, p.Name, p.PublicKey)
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
		if sameKey(k.SSHKey, publicKey) {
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

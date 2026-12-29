package aws

import (
	"context"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// sameKey compares the key itself: what follows it is a comment.
func sameKey(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	return len(x) > 1 && len(y) > 1 && x[0] == y[0] && x[1] == y[1]
}

// ensureIn puts a key in one region and says whether it was missing. EC2 keeps
// keys per region and by name.
func ensureIn(ctx context.Context, r aws.EC2Region, name, publicKey string, l contract.Labels) (bool, error) {
	if name == "" || len(strings.Fields(publicKey)) < 2 {
		return false, protocol.Invalid("publicKey", "The SSH key needs a name and a public key.")
	}
	there, err := r.KeyPairs(ctx, aws.Where("key-name", name))
	if err != nil {
		return false, err
	}
	if len(there) > 0 {
		if !sameKey(there[0].PublicKey, publicKey) {
			return false, protocol.Errorf(protocol.Conflict, "Another SSH key named %q already exists in this AWS account.", name)
		}
		return false, nil
	}
	err = aws.Tell(ctx, r.API.ImportKeyPair, &ec2.ImportKeyPairInput{KeyName: &name, PublicKeyMaterial: []byte(publicKey),
		TagSpecifications: tagged(types.ResourceTypeKeyPair, name, l, false)})
	// Another run may have put it there since.
	return true, already(err, "InvalidKeyPair.Duplicate")
}

func ensureKey(ctx context.Context, c *protocol.Connection, p contract.EnsureSSHKeyParams) (contract.EnsureSSHKeyResult, error) {
	a, err := open(c)
	if err != nil {
		return contract.EnsureSSHKeyResult{}, err
	}
	regions, err := a.regions(ctx)
	if err != nil {
		return contract.EnsureSSHKeyResult{}, err
	}
	// One region is enough to hold it: a server gets it in its own when it is
	// made.
	region := home
	if !slices.Contains(regions, region) {
		region = regions[0]
	}
	made, err := ensureIn(ctx, a.in(region), p.Name, p.PublicKey, p.Labels)
	return contract.EnsureSSHKeyResult{Key: contract.SSHKey{Ref: contract.Ref{ID: p.Name}, Name: p.Name, PublicKey: p.PublicKey, Labels: p.Labels}, Created: made}, err
}

func listKeys(ctx context.Context, c *protocol.Connection, _ module.None) (contract.SSHKeysResult, error) {
	out := contract.SSHKeysResult{Keys: []contract.SSHKey{}}
	found, err := inAll(ctx, c, func(ctx context.Context, r aws.EC2Region) ([]aws.KeyPair, error) { return r.KeyPairs(ctx) })
	if err != nil {
		return out, err
	}
	for _, k := range found {
		if !slices.ContainsFunc(out.Keys, func(o contract.SSHKey) bool { return o.Name == k.Name }) {
			made := k.Created
			out.Keys = append(out.Keys, contract.SSHKey{Ref: contract.Ref{ID: k.Name}, Name: k.Name, PublicKey: strings.TrimSpace(k.PublicKey),
				Fingerprint: k.Fingerprint, Labels: labels(k.Tags), CreatedAt: &made})
		}
	}
	return out, nil
}

// deleteKey leaves alone a key of the same name that is not Flui's: it can be
// there in another region.
func deleteKey(ctx context.Context, c *protocol.Connection, p contract.RefParams) (module.None, error) {
	_, err := inAll(ctx, c, func(ctx context.Context, r aws.EC2Region) ([]none, error) {
		ours, err := r.KeyPairs(ctx, aws.Where("key-name", p.Ref.ID), aws.Where("tag:"+contract.LabelManagedBy, contract.ManagedByFlui))
		if err != nil || len(ours) == 0 {
			return nil, err
		}
		return nil, module.Gone(aws.Tell(ctx, r.API.DeleteKeyPair, &ec2.DeleteKeyPairInput{KeyName: &p.Ref.ID}))
	})
	return module.None{}, err
}

// inAll asks every region of the account and joins the answers.
func inAll[T any](ctx context.Context, c *protocol.Connection, f func(ctx context.Context, r aws.EC2Region) ([]T, error)) ([]T, error) {
	a, err := open(c)
	if err != nil {
		return nil, err
	}
	regions, err := a.regions(ctx)
	if err != nil {
		return nil, err
	}
	found, err := module.Everywhere(ctx, regions, func(ctx context.Context, region string) ([]T, error) { return f(ctx, a.in(region)) })
	return slices.Concat(found...), err
}

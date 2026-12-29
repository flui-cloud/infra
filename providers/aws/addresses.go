package aws

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

func toAddress(at aws.Address, region string) contract.FixedPublicAddress {
	return contract.FixedPublicAddress{Ref: contract.Ref{ID: at.ID, Location: region}, IP: at.IP, Server: at.Instance, Labels: labels(at.Tags)}
}

func listAddresses(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.AddressesResult, error) {
	out := contract.AddressesResult{Addresses: []contract.FixedPublicAddress{}}
	found, err := inAll(ctx, c, func(ctx context.Context, r aws.EC2Region) ([]contract.FixedPublicAddress, error) {
		all, err := r.Addresses(ctx, aws.Tagged(p.Labels)...)
		list := []contract.FixedPublicAddress{}
		for _, at := range all {
			list = append(list, toAddress(at, r.Name))
		}
		return list, err
	})
	out.Addresses = append(out.Addresses, found...)
	return out, err
}

func address(ctx context.Context, r aws.EC2Region, id string) (aws.Address, error) {
	return aws.Only(r.Addresses(ctx, aws.Where("allocation-id", id)))
}

// give hands a fixed address to a server, whoever has it. The mark comes
// first: by it the address goes with its server even when that is long gone.
func give(ctx context.Context, r aws.EC2Region, id, server string) error {
	err := aws.Tell(ctx, r.API.CreateTags, &ec2.CreateTagsInput{Resources: []string{id}, Tags: []types.Tag{{Key: new(serverTag), Value: &server}}})
	if err != nil {
		return err
	}
	return aws.Tell(ctx, r.API.AssociateAddress, &ec2.AssociateAddressInput{AllocationId: &id, InstanceId: &server, AllowReassociation: new(true)})
}

// moveAddress lets another server answer on an address the world already
// knows. The server that had it may be gone.
var moveAddress = flow("do", map[string]action[contract.MoveAddressParams, none]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.MoveAddressParams, none]) (steps.Next, error) {
		at, r, err := where(ctx, a, op.Params.Ref, address)
		if err != nil {
			return steps.Next{}, err
		}
		if r.Name == "" {
			return steps.Next{}, missing("fixed address")
		}
		if at.Tags.Map()[contract.LabelInstallation] != op.Installation {
			return steps.Next{}, foreign(at.ID)
		}
		i, in, err := where(ctx, a, op.Params.Server, instance)
		if err != nil {
			return steps.Next{}, err
		}
		if in.Name == "" {
			return steps.Next{}, missing("server")
		}
		if in.Name != r.Name {
			return steps.Next{}, protocol.Invalid("server", "The address is in %s and the server in %s. An address stays in its region.", r.Name, in.Name)
		}
		if at.Instance == i.ID && i.Public == at.IP {
			return steps.Finish(toAddress(at, r.Name)), nil
		}
		wait := waiting("Moving the address", "The address was not moved in time.")
		if at.Instance == i.ID && at.Tags.Map()[serverTag] == i.ID {
			return wait, nil
		}
		return wait, give(ctx, r, at.ID, i.ID)
	},
})

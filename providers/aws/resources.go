package aws

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ec2"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

func sorted(l map[string]string) []string { return slices.Sorted(maps.Keys(l)) }

// kind is one sort of thing in a region: how to find it and how to delete it.
type kind struct {
	is   contract.ResourceType
	id   string
	find func(ctx context.Context, r aws.EC2Region, f ...aws.Filter) ([]*contract.Resource, error)
	drop func(ctx context.Context, r aws.EC2Region, id string) error
}

func finder[T any](list func(r aws.EC2Region) func(ctx context.Context, f ...aws.Filter) ([]T, error), convert func(T, string) *contract.Resource) func(context.Context, aws.EC2Region, ...aws.Filter) ([]*contract.Resource, error) {
	return func(ctx context.Context, r aws.EC2Region, f ...aws.Filter) ([]*contract.Resource, error) {
		found, err := list(r)(ctx, f...)
		out := []*contract.Resource{}
		for _, one := range found {
			out = append(out, convert(one, r.Name))
		}
		return out, err
	}
}

func dropServer(ctx context.Context, r aws.EC2Region, id string) error {
	return aws.Tell(ctx, r.API.TerminateInstances, &ec2.TerminateInstancesInput{InstanceIds: []string{id}})
}

func dropVolume(ctx context.Context, r aws.EC2Region, id string) error {
	return aws.Tell(ctx, r.API.DeleteVolume, &ec2.DeleteVolumeInput{VolumeId: &id})
}

func dropAddress(ctx context.Context, r aws.EC2Region, id string) error {
	return aws.Tell(ctx, r.API.ReleaseAddress, &ec2.ReleaseAddressInput{AllocationId: &id})
}

func dropSubnet(ctx context.Context, r aws.EC2Region, id string) error {
	return aws.Tell(ctx, r.API.DeleteSubnet, &ec2.DeleteSubnetInput{SubnetId: &id})
}

func dropGroup(ctx context.Context, r aws.EC2Region, id string) error {
	return aws.Tell(ctx, r.API.DeleteSecurityGroup, &ec2.DeleteSecurityGroupInput{GroupId: &id})
}

func dropVPC(ctx context.Context, r aws.EC2Region, id string) error {
	return aws.Tell(ctx, r.API.DeleteVpc, &ec2.DeleteVpcInput{VpcId: &id})
}

// fresh is something AWS just said it made.
func fresh(id *string, r aws.EC2Region, name string) (*contract.Resource, error) {
	if id == nil || *id == "" {
		return nil, unsaid(nil)
	}
	return &contract.Resource{Ref: contract.Ref{ID: *id, Location: r.Name}, Name: name}, nil
}

// unsaid is the failure of a call that made something, or of an answer that
// does not say what.
func unsaid(err error) error {
	if err != nil {
		return err
	}
	return protocol.Errorf(protocol.Unavailable, "AWS did not say what it made.")
}

// kinds are in the order in which things can go: what uses another goes first.
var kinds = []kind{
	{contract.TypeServer, "instance-id",
		finder(func(r aws.EC2Region) func(context.Context, ...aws.Filter) ([]aws.Instance, error) { return r.Instances },
			func(i aws.Instance, region string) *contract.Resource { return instanceResource(region)(i) }),
		dropServer},
	{contract.TypeVolume, "volume-id",
		finder(func(r aws.EC2Region) func(context.Context, ...aws.Filter) ([]aws.Volume, error) { return r.Volumes }, volumeResource),
		func(ctx context.Context, r aws.EC2Region, id string) error {
			v, err := volume(ctx, r, id)
			if err != nil || v.State == "deleting" {
				return err
			}
			if free, err := release(ctx, r, v); err != nil || !free {
				return err
			}
			return dropVolume(ctx, r, id)
		}},
	{contract.TypeAddress, "allocation-id",
		finder(func(r aws.EC2Region) func(context.Context, ...aws.Filter) ([]aws.Address, error) { return r.Addresses },
			func(at aws.Address, region string) *contract.Resource { return addressResource(region)(at) }),
		dropAddress},
	{contract.TypeSubnet, "subnet-id",
		finder(func(r aws.EC2Region) func(context.Context, ...aws.Filter) ([]aws.Subnet, error) { return r.Subnets },
			func(s aws.Subnet, region string) *contract.Resource {
				return resource(contract.TypeSubnet, s.ID, region, s.Tags, time.Time{})
			}),
		dropSubnet},
	{contract.TypeGateway, "internet-gateway-id",
		finder(func(r aws.EC2Region) func(context.Context, ...aws.Filter) ([]aws.Gateway, error) { return r.Gateways },
			func(g aws.Gateway, region string) *contract.Resource {
				return resource(contract.TypeGateway, g.ID, region, g.Tags, time.Time{})
			}),
		func(ctx context.Context, r aws.EC2Region, id string) error {
			g, err := aws.Only(r.Gateways(ctx, aws.Where("internet-gateway-id", id)))
			if err != nil {
				return err
			}
			return dropGateway(ctx, r, g)
		}},
	{contract.TypeFirewall, "group-id",
		finder(func(r aws.EC2Region) func(context.Context, ...aws.Filter) ([]aws.Group, error) { return r.Groups },
			func(g aws.Group, region string) *contract.Resource {
				return resource(contract.TypeFirewall, g.ID, region, g.Tags, time.Time{})
			}),
		dropGroup},
	{contract.TypeNetwork, networkID,
		finder(func(r aws.EC2Region) func(context.Context, ...aws.Filter) ([]aws.VPC, error) { return r.VPCs },
			func(v aws.VPC, region string) *contract.Resource {
				return resource(contract.TypeNetwork, v.ID, region, v.Tags, time.Time{})
			}),
		dropVPC},
}

func findResources(ctx context.Context, c *protocol.Connection, p contract.FindParams) (contract.FindResult, error) {
	out := contract.FindResult{Resources: []contract.Resource{}}
	if p.Installation == "" {
		return out, protocol.Invalid("installation", "Say which installation of Flui to look for.")
	}
	want := map[string]string{contract.LabelInstallation: p.Installation}
	if p.Key != "" {
		want[contract.LabelKey] = p.Key
	}
	found, err := inAll(ctx, c, func(ctx context.Context, r aws.EC2Region) ([]*contract.Resource, error) {
		all := []*contract.Resource{}
		for _, k := range kinds {
			some, err := k.find(ctx, r, aws.Tagged(want)...)
			if err != nil {
				return nil, err
			}
			all = append(all, some...)
		}
		return all, nil
	})
	if err != nil {
		return out, err
	}
	for _, r := range found {
		out.Resources = append(out.Resources, *r)
	}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	users, err := usersWith(ctx, a, want)
	out.Resources = append(out.Resources, users...)
	return out, err
}

func usersWith(ctx context.Context, a account, want map[string]string) ([]contract.Resource, error) {
	users, err := a.Users(ctx, usersPath)
	if protocol.Is(err, protocol.PermissionDenied) {
		// Without this permission no storage key could have been made either.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := []contract.Resource{}
	for _, u := range users {
		full, err := a.User(ctx, u.Name)
		if protocol.Is(err, protocol.NotFound) {
			continue
		}
		if err != nil {
			return out, err
		}
		if module.Has(full.Tags.Map(), want) {
			out = append(out, *userResource(full))
		}
	}
	return out, nil
}

// deleteState remembers what was already asked to go: from then on, not
// finding it means it is gone, however recent it is.
type deleteState struct {
	Asked map[string]bool `json:"asked,omitempty"`
}

// kindOf is one the first step already knows.
func kindOf(t contract.ResourceType) kind {
	return kinds[slices.IndexFunc(kinds, func(k kind) bool { return k.is == t })]
}

func leavingOrder() []contract.ResourceType {
	out := []contract.ResourceType{}
	for _, k := range kinds {
		out = append(out, k.is)
	}
	return append(out, contract.TypeIdentity)
}

type deletion = steps.Op[contract.DeleteResourcesParams, deleteState]

var deleteResources = flow("read", map[string]action[contract.DeleteResourcesParams, deleteState]{
	"read": func(_ context.Context, _ account, op *deletion) (steps.Next, error) {
		for _, r := range op.Params.Resources {
			if r.Type != contract.TypeIdentity && !slices.ContainsFunc(kinds, func(k kind) bool { return k.is == r.Type }) {
				return steps.Next{}, protocol.Invalid("resources", "This module does not know how to delete a %s.", r.Type)
			}
		}
		op.Resources = op.Params.Resources
		return steps.Go("do"), nil
	},
	"do": func(ctx context.Context, a account, op *deletion) (steps.Next, error) {
		return steps.Drain(op, "do", leavingOrder(), func(r *contract.Resource) (steps.Next, error) {
			if r.Type == contract.TypeIdentity {
				return removeUser(ctx, a, op, *r)
			}
			return remove(ctx, a, op, kindOf(r.Type), r)
		})
	},
})

func foreign(id string) error {
	return protocol.Errorf(protocol.InvalidRequest, "%s does not belong to this installation of Flui.", id)
}

const (
	goingAway = "Deleting what was made"
	slowToGo  = "AWS did not delete everything in time."
)

// remove deletes one thing and goes on once AWS no longer shows it.
func remove(ctx context.Context, a account, op *deletion, k kind, r *contract.Resource) (steps.Next, error) {
	there, in, err := where(ctx, a, r.Ref, func(ctx context.Context, in aws.EC2Region, id string) (*contract.Resource, error) {
		return aws.Only(k.find(ctx, in, aws.Where(k.id, id)))
	})
	if err != nil {
		return steps.Next{}, err
	}
	if in.Name == "" {
		if op.Young(r, settle) && !op.State.Asked[r.ID] {
			return waiting("Waiting for AWS to show what to delete", slowToGo), nil
		}
		op.Forget(r.Type, r.ID)
		return steps.Go("do"), nil
	}
	ours, err := k.find(ctx, in, aws.Where(k.id, there.ID), aws.Where("tag:"+contract.LabelInstallation, op.Installation))
	if err != nil {
		return steps.Next{}, err
	}
	if len(ours) == 0 {
		// It may have gone between the two reads.
		_, err := aws.Only(k.find(ctx, in, aws.Where(k.id, there.ID)))
		if protocol.Is(err, protocol.NotFound) {
			return waiting(goingAway, slowToGo), nil
		}
		if err != nil {
			return steps.Next{}, err
		}
		return steps.Next{}, foreign(r.ID)
	}
	if err := busy(k.drop(ctx, in, there.ID)); err != nil {
		return steps.Next{}, err
	}
	if op.State.Asked == nil {
		op.State.Asked = map[string]bool{}
	}
	op.State.Asked[r.ID] = true
	return waiting(goingAway, slowToGo), nil
}

func removeUser(ctx context.Context, a account, op *deletion, r contract.Resource) (steps.Next, error) {
	u, err := a.User(ctx, r.ID)
	if protocol.Is(err, protocol.NotFound) {
		if op.Young(&r, settle) && !op.State.Asked[r.ID] {
			return waiting("Waiting for AWS to show what to delete", slowToGo), nil
		}
		op.Forget(r.Type, r.ID)
		return steps.Go("do"), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	if u.Tags.Map()[contract.LabelInstallation] != op.Installation {
		return steps.Next{}, foreign(r.ID)
	}
	if op.State.Asked == nil {
		op.State.Asked = map[string]bool{}
	}
	op.State.Asked[r.ID] = true
	_, err = dropUser(ctx, a, r.ID)
	return waiting(goingAway, slowToGo), err
}

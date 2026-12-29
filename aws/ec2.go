package aws

import (
	"context"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/flui-cloud/infra/protocol"
)

// EC2Region is EC2 in one region. What changes something goes through API.
type EC2Region struct {
	API  *ec2.Client
	Name string
}

// Filter narrows a list. Several values are alternatives.
type Filter = types.Filter

func Where(name string, values ...string) Filter { return Filter{Name: &name, Values: values} }

// Tagged are the filters for things carrying every one of these labels.
func Tagged(labels map[string]string) []Filter {
	out := []Filter{}
	for k, v := range labels {
		out = append(out, Where("tag:"+k, v))
	}
	return out
}

type pages[O any] interface {
	HasMorePages() bool
	NextPage(context.Context, ...func(*ec2.Options)) (*O, error)
}

// all reads a list to its end.
func all[O, S, T any](ctx context.Context, p pages[O], take func(*O) []S, read func(S) T) ([]T, error) {
	out := []T{}
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, refusal(ctx, err)
		}
		out = append(out, each(take(page), read)...)
	}
	return out, nil
}

func each[S, T any](found []S, read func(S) T) []T {
	out := make([]T, 0, len(found))
	for _, one := range found {
		out = append(out, read(one))
	}
	return out
}

// Regions are the names of the ones turned on for this account.
func (r EC2Region) Regions(ctx context.Context) ([]string, error) {
	out, err := Ask(ctx, r.API.DescribeRegions, &ec2.DescribeRegionsInput{})
	if err != nil {
		return nil, err
	}
	return each(out.Regions, func(r types.Region) string { return sdk.ToString(r.RegionName) }), nil
}

func (r EC2Region) Zones(ctx context.Context) ([]Zone, error) {
	out, err := Ask(ctx, r.API.DescribeAvailabilityZones, &ec2.DescribeAvailabilityZonesInput{})
	if err != nil {
		return nil, err
	}
	return each(out.AvailabilityZones, zone), nil
}

// Instances leaves out the ones already gone, which EC2 goes on showing for
// about an hour.
func (r EC2Region) Instances(ctx context.Context, filters ...Filter) ([]Instance, error) {
	return r.Ended(ctx, append(filters, Where("instance-state-name", "pending", "running", "shutting-down", "stopping", "stopped"))...)
}

// Ended are the instances with the ones already gone.
func (r EC2Region) Ended(ctx context.Context, filters ...Filter) ([]Instance, error) {
	in := &ec2.DescribeInstancesInput{Filters: filters, MaxResults: sdk.Int32(1000)}
	return all(ctx, ec2.NewDescribeInstancesPaginator(r.API, in), func(o *ec2.DescribeInstancesOutput) []types.Instance {
		out := []types.Instance{}
		for _, one := range o.Reservations {
			out = append(out, one.Instances...)
		}
		return out
	}, instance)
}

func (r EC2Region) Volumes(ctx context.Context, filters ...Filter) ([]Volume, error) {
	in := &ec2.DescribeVolumesInput{Filters: filters, MaxResults: sdk.Int32(500)}
	return all(ctx, ec2.NewDescribeVolumesPaginator(r.API, in), func(o *ec2.DescribeVolumesOutput) []types.Volume { return o.Volumes }, volume)
}

func (r EC2Region) VPCs(ctx context.Context, filters ...Filter) ([]VPC, error) {
	return all(ctx, ec2.NewDescribeVpcsPaginator(r.API, &ec2.DescribeVpcsInput{Filters: filters}),
		func(o *ec2.DescribeVpcsOutput) []types.Vpc { return o.Vpcs }, vpc)
}

func (r EC2Region) Subnets(ctx context.Context, filters ...Filter) ([]Subnet, error) {
	return all(ctx, ec2.NewDescribeSubnetsPaginator(r.API, &ec2.DescribeSubnetsInput{Filters: filters}),
		func(o *ec2.DescribeSubnetsOutput) []types.Subnet { return o.Subnets }, subnet)
}

func (r EC2Region) Gateways(ctx context.Context, filters ...Filter) ([]Gateway, error) {
	return all(ctx, ec2.NewDescribeInternetGatewaysPaginator(r.API, &ec2.DescribeInternetGatewaysInput{Filters: filters}),
		func(o *ec2.DescribeInternetGatewaysOutput) []types.InternetGateway { return o.InternetGateways }, gateway)
}

func (r EC2Region) RouteTables(ctx context.Context, filters ...Filter) ([]RouteTable, error) {
	return all(ctx, ec2.NewDescribeRouteTablesPaginator(r.API, &ec2.DescribeRouteTablesInput{Filters: filters}),
		func(o *ec2.DescribeRouteTablesOutput) []types.RouteTable { return o.RouteTables }, routeTable)
}

func (r EC2Region) Addresses(ctx context.Context, filters ...Filter) ([]Address, error) {
	out, err := Ask(ctx, r.API.DescribeAddresses, &ec2.DescribeAddressesInput{Filters: filters})
	if err != nil {
		return nil, err
	}
	return each(out.Addresses, address), nil
}

func (r EC2Region) Groups(ctx context.Context, filters ...Filter) ([]Group, error) {
	return all(ctx, ec2.NewDescribeSecurityGroupsPaginator(r.API, &ec2.DescribeSecurityGroupsInput{Filters: filters}),
		func(o *ec2.DescribeSecurityGroupsOutput) []types.SecurityGroup { return o.SecurityGroups }, group)
}

func (r EC2Region) KeyPairs(ctx context.Context, filters ...Filter) ([]KeyPair, error) {
	out, err := Ask(ctx, r.API.DescribeKeyPairs, &ec2.DescribeKeyPairsInput{Filters: filters, IncludePublicKey: sdk.Bool(true)})
	if err != nil {
		return nil, err
	}
	return each(out.KeyPairs, keyPair), nil
}

func (r EC2Region) Images(ctx context.Context, owner string, filters ...Filter) ([]Image, error) {
	return all(ctx, ec2.NewDescribeImagesPaginator(r.API, &ec2.DescribeImagesInput{Owners: []string{owner}, Filters: filters}),
		func(o *ec2.DescribeImagesOutput) []types.Image { return o.Images }, image)
}

func (r EC2Region) InstanceTypes(ctx context.Context, filters ...Filter) ([]InstanceType, error) {
	in := &ec2.DescribeInstanceTypesInput{Filters: filters, MaxResults: sdk.Int32(100)}
	return all(ctx, ec2.NewDescribeInstanceTypesPaginator(r.API, in),
		func(o *ec2.DescribeInstanceTypesOutput) []types.InstanceTypeInfo { return o.InstanceTypes }, instanceType)
}

// Offerings says in which zones machines can be had.
func (r EC2Region) Offerings(ctx context.Context, filters ...Filter) ([]Offering, error) {
	in := &ec2.DescribeInstanceTypeOfferingsInput{Filters: filters, LocationType: types.LocationTypeAvailabilityZone, MaxResults: sdk.Int32(1000)}
	return all(ctx, ec2.NewDescribeInstanceTypeOfferingsPaginator(r.API, in),
		func(o *ec2.DescribeInstanceTypeOfferingsOutput) []types.InstanceTypeOffering {
			return o.InstanceTypeOfferings
		}, offering)
}

// Only is the one thing with an id, or not_found.
func Only[T any](found []T, err error) (T, error) {
	var none T
	if err != nil {
		return none, err
	}
	if len(found) == 0 {
		return none, protocol.Errorf(protocol.NotFound, "There is nothing with that id at AWS.")
	}
	return found[0], nil
}

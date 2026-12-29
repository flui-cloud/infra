package aws

import (
	"context"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	anywhere                 = "0.0.0.0/0"
	widest, narrowest        = 16, 28
	gatewayRole, networkRole = "gateway", mainRole
)

func cidr(field, text string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(text)
	if err != nil || !p.Addr().Is4() || p != p.Masked() {
		return p, protocol.Invalid(field, "%q is not a range of addresses like 10.0.0.0/16.", text)
	}
	if p.Bits() < widest || p.Bits() > narrowest {
		return p, protocol.Invalid(field, "AWS takes ranges from /%d to /%d, and %s is not one.", widest, narrowest, text)
	}
	return p, nil
}

func subnetRole(text string) string { return "subnet-" + hash(text, 8) }

type networkState struct {
	Subnet int `json:"subnet,omitempty"`
}

type wiring = steps.Op[contract.CreateNetworkParams, networkState]

// createNetwork makes a network that reaches the internet. The routes go in
// the table every network is born with, which is deleted along with it.
var createNetwork = flow("network", map[string]action[contract.CreateNetworkParams, networkState]{
	"network": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		whole, err := cidr("range", op.Params.Range)
		if err != nil {
			return steps.Next{}, err
		}
		r, _, err := a.resolve(ctx, "location", op.Params.Location)
		if err != nil {
			return steps.Next{}, err
		}
		for _, one := range op.Params.Subnets {
			part, err := cidr("subnets", one.Range)
			if err != nil {
				return steps.Next{}, err
			}
			if !whole.Contains(part.Addr()) || part.Bits() < whole.Bits() {
				return steps.Next{}, protocol.Invalid("subnets", "%s is not inside %s.", one.Range, op.Params.Range)
			}
			if one.Location != "" && regionOf(one.Location) != r.Name {
				return steps.Next{}, protocol.Invalid("subnets", "A network of AWS is in one region, and %s is not in %s.", one.Location, r.Name)
			}
		}
		_, wait, err := op.Create(ctx, steps.Creation{Type: contract.TypeNetwork, Role: networkRole, Settle: settle,
			Find: func(ctx context.Context) (*contract.Resource, error) {
				return findOne(ctx, op.Params.Name, mine(op, networkRole), r.VPCs, func(v aws.VPC) *contract.Resource {
					return resource(contract.TypeNetwork, v.ID, r.Name, v.Tags, time.Time{})
				})
			},
			Create: func(ctx context.Context) (*contract.Resource, error) {
				made, err := aws.Ask(ctx, r.API.CreateVpc, &ec2.CreateVpcInput{CidrBlock: &op.Params.Range,
					TagSpecifications: tagged(types.ResourceTypeVpc, op.Params.Name, op.Labels(networkRole, op.Params.Labels), true)})
				if err != nil || made.Vpc == nil {
					return nil, unsaid(err)
				}
				return fresh(made.Vpc.VpcId, r, op.Params.Name)
			}})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("gateway"), nil
	},
	"gateway": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		r := a.in(regionOf(op.Params.Location))
		_, wait, err := op.Create(ctx, steps.Creation{Type: contract.TypeGateway, Role: gatewayRole, Settle: settle,
			Find: func(ctx context.Context) (*contract.Resource, error) {
				return findOne(ctx, "", mine(op, gatewayRole), r.Gateways, func(g aws.Gateway) *contract.Resource {
					return resource(contract.TypeGateway, g.ID, r.Name, g.Tags, time.Time{})
				})
			},
			Create: func(ctx context.Context) (*contract.Resource, error) {
				made, err := aws.Ask(ctx, r.API.CreateInternetGateway, &ec2.CreateInternetGatewayInput{
					TagSpecifications: tagged(types.ResourceTypeInternetGateway, op.Params.Name, op.Labels(gatewayRole, op.Params.Labels), true)})
				if err != nil || made.InternetGateway == nil {
					return nil, unsaid(err)
				}
				return fresh(made.InternetGateway.InternetGatewayId, r, op.Params.Name)
			}})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("join"), nil
	},
	"join": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		network, gateway := op.Resource(contract.TypeNetwork, networkRole), op.Resource(contract.TypeGateway, gatewayRole)
		r := a.in(network.Location)
		err := aws.Tell(ctx, r.API.AttachInternetGateway, &ec2.AttachInternetGatewayInput{InternetGatewayId: &gateway.ID, VpcId: &network.ID})
		return early(op, steps.Go("route"), already(err, "Resource.AlreadyAssociated"), network, gateway)
	},
	"route": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		network, gateway := op.Resource(contract.TypeNetwork, networkRole), op.Resource(contract.TypeGateway, gatewayRole)
		r := a.in(network.Location)
		table, err := aws.Only(r.RouteTables(ctx, inNetwork(network.ID), aws.Where("association.main", "true")))
		if err == nil {
			err = aws.Tell(ctx, r.API.CreateRoute, &ec2.CreateRouteInput{RouteTableId: &table.ID, DestinationCidrBlock: new(anywhere), GatewayId: &gateway.ID})
		}
		return early(op, steps.Go("subnet"), already(err, "RouteAlreadyExists"), network, gateway)
	},
	"subnet": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		network, wanted := op.Resource(contract.TypeNetwork, networkRole), op.Params.Subnets
		if len(wanted) == 0 {
			wanted = []contract.SubnetParams{{Range: op.Params.Range, Location: op.Params.Location}}
		}
		if op.State.Subnet >= len(wanted) {
			return steps.Go("result"), nil
		}
		one := wanted[op.State.Subnet]
		if one.Location == "" {
			one.Location = op.Params.Location
		}
		wait, err := makeSubnet(ctx, a, op, network, op.Params.Name, one, op.Params.Labels)
		if wait != nil || err != nil {
			return early(op, steps.OrWait(wait), err, network)
		}
		op.State.Subnet++
		return steps.Go("subnet"), nil
	},
	"result": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		network := op.Resource(contract.TypeNetwork, networkRole)
		out, err := fullNetwork(ctx, a.in(network.Location), network.ID)
		if err == nil && len(out.Subnets) < max(len(op.Params.Subnets), 1) {
			return waiting("Waiting for the network", "The network was not ready in time."), nil
		}
		return early(op, steps.Finish(out), err, network)
	},
})

// findOne looks for something by its labels, and refuses a name in use when a
// name is given.
func findOne[T any](ctx context.Context, name string, want map[string]string, list func(ctx context.Context, f ...aws.Filter) ([]T, error),
	convert func(T) *contract.Resource) (*contract.Resource, error) {
	found, err := list(ctx, aws.Tagged(want)...)
	if err != nil {
		return nil, err
	}
	if len(found) > 0 {
		return convert(found[0]), nil
	}
	if name == "" {
		return nil, nil
	}
	found, err = list(ctx, aws.Where("tag:"+nameTag, name))
	if err != nil {
		return nil, err
	}
	if len(found) > 0 {
		return nil, taken(name)
	}
	return nil, nil
}

const networkID = "vpc-id"

func inNetwork(id string) aws.Filter { return aws.Where(networkID, id) }

func makeSubnet[P, S any](ctx context.Context, a account, op *steps.Op[P, S], network *contract.Resource, name string,
	one contract.SubnetParams, more contract.Labels) (*steps.Next, error) {
	r := a.in(network.Location)
	zone := zoneOf(one.Location)
	if zone == "" {
		zones, err := a.zones(ctx, r.Name)
		if err != nil {
			return nil, err
		}
		if len(zones) == 0 {
			return nil, protocol.Errorf(protocol.Capacity, "AWS has no zone open in %s right now.", r.Name)
		}
		zone = zones[0]
	}
	role := subnetRole(one.Range)
	want := mine(op, role)
	_, wait, err := op.Create(ctx, steps.Creation{Type: contract.TypeSubnet, Role: role, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			found, err := r.Subnets(ctx, append(aws.Tagged(want), inNetwork(network.ID))...)
			if err != nil || len(found) == 0 {
				return nil, err
			}
			return resource(contract.TypeSubnet, found[0].ID, r.Name, found[0].Tags, time.Time{}), nil
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			made, err := aws.Ask(ctx, r.API.CreateSubnet, &ec2.CreateSubnetInput{VpcId: &network.ID, CidrBlock: &one.Range, AvailabilityZone: &zone,
				TagSpecifications: tagged(types.ResourceTypeSubnet, name, op.Labels(role, more), true)})
			if err != nil || made.Subnet == nil {
				return nil, unsaid(err)
			}
			return fresh(made.Subnet.SubnetId, r, name)
		}})
	return wait, err
}

func toNetwork(v aws.VPC, region string, subnets []aws.Subnet, servers []aws.Instance) contract.Network {
	out := contract.Network{Ref: contract.Ref{ID: v.ID, Location: region}, Name: v.Tags.Map()[nameTag], Range: v.Range,
		Subnets: []contract.Subnet{}, Servers: []string{}, Labels: labels(v.Tags)}
	if made, err := time.Parse(time.RFC3339, v.Tags.Map()[madeTag]); err == nil {
		out.CreatedAt = &made
	}
	for _, s := range subnets {
		if s.Network != v.ID {
			continue
		}
		one := contract.Subnet{ID: s.ID, Range: s.Range, Location: s.Zone}
		// AWS keeps the first address of every subnet for its router.
		if p, err := netip.ParsePrefix(s.Range); err == nil {
			one.Gateway = p.Addr().Next().String()
		}
		out.Subnets = append(out.Subnets, one)
	}
	slices.SortFunc(out.Subnets, func(x, y contract.Subnet) int {
		p, _ := netip.ParsePrefix(x.Range)
		q, _ := netip.ParsePrefix(y.Range)
		return p.Addr().Compare(q.Addr())
	})
	for _, i := range servers {
		if i.Network == v.ID {
			out.Servers = append(out.Servers, i.ID)
		}
	}
	return out
}

func vpc(ctx context.Context, r aws.EC2Region, id string) (aws.VPC, error) {
	return aws.Only(r.VPCs(ctx, inNetwork(id)))
}

func fullNetwork(ctx context.Context, r aws.EC2Region, id string) (contract.Network, error) {
	v, err := vpc(ctx, r, id)
	if err != nil {
		return contract.Network{}, err
	}
	subnets, err := r.Subnets(ctx, inNetwork(id))
	if err != nil {
		return contract.Network{}, err
	}
	servers, err := r.Instances(ctx, inNetwork(id))
	return toNetwork(v, r.Name, subnets, servers), err
}

// listNetworks leaves out the network AWS gives every account.
func listNetworks(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.NetworksResult, error) {
	out := contract.NetworksResult{Networks: []contract.Network{}}
	found, err := inAll(ctx, c, func(ctx context.Context, r aws.EC2Region) ([]contract.Network, error) {
		all, err := r.VPCs(ctx, append(aws.Tagged(p.Labels), aws.Where("is-default", "false"))...)
		if err != nil || len(all) == 0 {
			return nil, err
		}
		subnets, err := r.Subnets(ctx)
		if err != nil {
			return nil, err
		}
		servers, err := r.Instances(ctx)
		list := []contract.Network{}
		for _, v := range all {
			list = append(list, toNetwork(v, r.Name, subnets, servers))
		}
		return list, err
	})
	out.Networks = append(out.Networks, found...)
	return out, err
}

// networkRegion is where a network is, or an empty name when it is nowhere.
func networkRegion(ctx context.Context, a account, ref contract.Ref) (aws.VPC, aws.EC2Region, error) {
	return where(ctx, a, ref, vpc)
}

func getNetwork(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Network, error) {
	a, err := open(c)
	if err != nil {
		return contract.Network{}, err
	}
	v, r, err := networkRegion(ctx, a, p.Ref)
	if err != nil {
		return contract.Network{}, err
	}
	if r.Name == "" {
		return contract.Network{}, missing("network")
	}
	return fullNetwork(ctx, r, v.ID)
}

// deleteNetwork takes with it the subnets and the way to the internet, one
// per call and only once no server is left.
var deleteNetwork = flow("do", map[string]action[contract.RefParams, none]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		v, r, err := networkRegion(ctx, a, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if r.Name == "" {
			return steps.Finish(nil), nil
		}
		return waiting("Deleting the network", "The network was not deleted in time. Something may still be in it."), busy(emptyNetwork(ctx, r, v))
	},
})

// busy leaves to the next round what AWS refuses while something else goes.
func busy(err error) error {
	if protocol.Is(err, protocol.Conflict) && code(err) != "" {
		return nil
	}
	return module.Gone(err)
}

func emptyNetwork(ctx context.Context, r aws.EC2Region, v aws.VPC) error {
	if v.Default {
		return protocol.Errorf(protocol.InvalidRequest, "This is the network AWS gives every account. Flui does not delete it.")
	}
	servers, err := r.Instances(ctx, inNetwork(v.ID))
	if err != nil {
		return err
	}
	if len(servers) > 0 {
		return protocol.Errorf(protocol.Conflict, "A server is still connected to the network.").After(2 * pace)
	}
	subnets, err := r.Subnets(ctx, inNetwork(v.ID))
	if err != nil {
		return err
	}
	if len(subnets) > 0 {
		return dropSubnet(ctx, r, subnets[0].ID)
	}
	gateways, err := r.Gateways(ctx, aws.Where("attachment.vpc-id", v.ID))
	if err != nil {
		return err
	}
	for _, g := range gateways {
		if err := dropGateway(ctx, r, g); err != nil {
			return err
		}
	}
	return dropVPC(ctx, r, v.ID)
}

func dropGateway(ctx context.Context, r aws.EC2Region, g aws.Gateway) error {
	for _, network := range g.Networks {
		err := aws.Tell(ctx, r.API.DetachInternetGateway, &ec2.DetachInternetGatewayInput{InternetGatewayId: &g.ID, VpcId: &network})
		if err = already(err, "Gateway.NotAttached"); err != nil {
			return err
		}
	}
	return module.Gone(aws.Tell(ctx, r.API.DeleteInternetGateway, &ec2.DeleteInternetGatewayInput{InternetGatewayId: &g.ID}))
}

var addSubnet = flow("do", map[string]action[contract.ChangeSubnetParams, none]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.ChangeSubnetParams, none]) (steps.Next, error) {
		if _, err := cidr("range", op.Params.Subnet.Range); err != nil {
			return steps.Next{}, err
		}
		v, r, err := networkRegion(ctx, a, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if r.Name == "" {
			return steps.Next{}, missing("network")
		}
		if at := op.Params.Subnet.Location; at != "" && regionOf(at) != r.Name {
			return steps.Next{}, protocol.Invalid("location", "This network is in %s, and %s is not.", r.Name, at)
		}
		network := resource(contract.TypeNetwork, v.ID, r.Name, v.Tags, time.Time{})
		wait, err := makeSubnet(ctx, a, op, network, v.Tags.Map()[nameTag], op.Params.Subnet, nil)
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		out, err := fullNetwork(ctx, r, v.ID)
		if err == nil && !slices.ContainsFunc(out.Subnets, func(s contract.Subnet) bool { return s.Range == op.Params.Subnet.Range }) {
			return waiting("Waiting for the subnet", "The subnet was not ready in time."), nil
		}
		return steps.Finish(out), err
	},
})

var deleteSubnet = flow("do", map[string]action[contract.ChangeSubnetParams, none]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.ChangeSubnetParams, none]) (steps.Next, error) {
		v, r, err := networkRegion(ctx, a, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if r.Name == "" {
			return steps.Next{}, missing("network")
		}
		found, err := r.Subnets(ctx, inNetwork(v.ID), aws.Where("cidr-block", op.Params.Subnet.Range))
		if err != nil {
			return steps.Next{}, err
		}
		if len(found) == 0 {
			out, err := fullNetwork(ctx, r, v.ID)
			return steps.Finish(out), err
		}
		servers, err := r.Instances(ctx, aws.Where("subnet-id", found[0].ID))
		if err != nil {
			return steps.Next{}, err
		}
		if len(servers) > 0 {
			return steps.Next{}, protocol.Errorf(protocol.Conflict, "%s still has %s in this subnet.", v.Tags.Map()[nameTag], count(len(servers)))
		}
		err = busy(dropSubnet(ctx, r, found[0].ID))
		return waiting("Deleting the subnet", "The subnet was not deleted in time."), err
	},
})

func count(servers int) string {
	if servers == 1 {
		return "a server"
	}
	return strconv.Itoa(servers) + " servers"
}

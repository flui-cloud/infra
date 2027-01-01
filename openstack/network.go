package openstack

import (
	"context"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/attributestags"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/external"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/networks"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/subnets"
	"github.com/gophercloud/gophercloud/v2/pagination"
)

type (
	SubnetInfo = subnets.Subnet
	Port       = ports.Port
	FixedIP    = ports.IP
)

// Guarded says whether the cloud looks at what goes through a network or a
// port. It is missing where the cloud cannot turn that off.
type Guarded struct {
	PortSecurity *bool `json:"port_security_enabled"`
}

// Open is a network or a port where no security group can be used.
func (g Guarded) Open() bool { return g.PortSecurity != nil && !*g.PortSecurity }

// NetworkInfo is a network, and whether it leads to the internet.
type NetworkInfo struct {
	networks.Network
	external.NetworkExternalExt
	Guarded
}

func (s *Session) Networks(ctx context.Context, region string) ([]NetworkInfo, error) {
	return list(ctx, s, Network, region, func(p pagination.Page) ([]NetworkInfo, error) {
		var out []NetworkInfo
		return out, networks.ExtractNetworksInto(p, &out)
	}, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		return networks.List(c, networks.ListOpts{Marker: marker})
	})
}

func (s *Session) NetworkByID(ctx context.Context, region, id string) (NetworkInfo, error) {
	return ask(ctx, s, Network, region, func(c *gophercloud.ServiceClient) (NetworkInfo, error) {
		var out NetworkInfo
		err := networks.Get(ctx, c, part(id)).ExtractInto(&out)
		return out, err
	})
}

func (s *Session) CreateNetwork(ctx context.Context, region, name string) (NetworkInfo, error) {
	return ask(ctx, s, Network, region, func(c *gophercloud.ServiceClient) (NetworkInfo, error) {
		var out NetworkInfo
		err := networks.Create(ctx, c, networks.CreateOpts{Name: name}).ExtractInto(&out)
		return out, err
	})
}

func (s *Session) TagNetwork(ctx context.Context, region, id string, tags []string) error {
	return tell(ctx, s, Network, region, func(c *gophercloud.ServiceClient) error {
		return attributestags.ReplaceAll(ctx, c, "networks", part(id), attributestags.ReplaceAllOpts{Tags: tags}).Err
	})
}

func (s *Session) DeleteNetwork(ctx context.Context, region, id string) error {
	return tell(ctx, s, Network, region, func(c *gophercloud.ServiceClient) error { return networks.Delete(ctx, c, part(id)).ExtractErr() })
}

func (s *Session) Subnets(ctx context.Context, region string) ([]SubnetInfo, error) {
	return list(ctx, s, Network, region, subnets.ExtractSubnets, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		return subnets.List(c, subnets.ListOpts{Marker: marker})
	})
}

func (s *Session) SubnetByID(ctx context.Context, region, id string) (SubnetInfo, error) {
	return ask(ctx, s, Network, region, func(c *gophercloud.ServiceClient) (SubnetInfo, error) {
		return plain(subnets.Get(ctx, c, part(id)).Extract())
	})
}

// CreateSubnet makes a subnet without a gateway: with one, a server on it
// would be handed a second default route that leads nowhere. The library sends
// an empty gateway as none; left out, the cloud would add its own.
func (s *Session) CreateSubnet(ctx context.Context, region, network, name, cidr string) (SubnetInfo, error) {
	return ask(ctx, s, Network, region, func(c *gophercloud.ServiceClient) (SubnetInfo, error) {
		return plain(subnets.Create(ctx, c, subnets.CreateOpts{NetworkID: network, Name: name, CIDR: cidr,
			IPVersion: gophercloud.IPv4, EnableDHCP: new(true), GatewayIP: new("")}).Extract())
	})
}

func (s *Session) DeleteSubnet(ctx context.Context, region, id string) error {
	return tell(ctx, s, Network, region, func(c *gophercloud.ServiceClient) error { return subnets.Delete(ctx, c, part(id)).ExtractErr() })
}

func (s *Session) Ports(ctx context.Context, region string) ([]Port, error) {
	return list(ctx, s, Network, region, ports.ExtractPorts, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		return ports.List(c, ports.ListOpts{Marker: marker})
	})
}

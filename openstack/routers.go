package openstack

import (
	"context"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/routers"
	"github.com/gophercloud/gophercloud/v2/pagination"
)

type (
	Router = routers.Router
	// Address is a public one that is given to a port, which OpenStack calls a
	// floating IP.
	Address = floatingips.FloatingIP
)

func (s *Session) Routers(ctx context.Context, region string) ([]Router, error) {
	return list(ctx, s, Network, region, routers.ExtractRouters, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		return routers.List(c, routers.ListOpts{Marker: marker})
	})
}

// CreateRouter makes a router that leads to an external network.
func (s *Session) CreateRouter(ctx context.Context, region, external string, t Text) (Router, error) {
	return ask(ctx, s, Network, region, func(c *gophercloud.ServiceClient) (Router, error) {
		return plain(routers.Create(ctx, c, routers.CreateOpts{Name: t.Name, Description: t.Description,
			GatewayInfo: &routers.GatewayInfo{NetworkID: external}}).Extract())
	})
}

func (s *Session) DeleteRouter(ctx context.Context, region, id string) error {
	return tell(ctx, s, Network, region, func(c *gophercloud.ServiceClient) error { return routers.Delete(ctx, c, part(id)).ExtractErr() })
}

// Join puts a subnet behind a router.
func (s *Session) Join(ctx context.Context, region, router, subnet string) error {
	return tell(ctx, s, Network, region, func(c *gophercloud.ServiceClient) error {
		return routers.AddInterface(ctx, c, part(router), routers.AddInterfaceOpts{SubnetID: subnet}).Err
	})
}

// Part takes a subnet away from a router.
func (s *Session) Part(ctx context.Context, region, router, subnet string) error {
	return tell(ctx, s, Network, region, func(c *gophercloud.ServiceClient) error {
		return routers.RemoveInterface(ctx, c, part(router), routers.RemoveInterfaceOpts{SubnetID: subnet}).Err
	})
}

func (s *Session) Addresses(ctx context.Context, region string) ([]Address, error) {
	return list(ctx, s, Network, region, floatingips.ExtractFloatingIPs, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		return floatingips.List(c, floatingips.ListOpts{Marker: marker})
	})
}

// CreateAddress takes an address of an external network for a port.
func (s *Session) CreateAddress(ctx context.Context, region, external, port, description string) (Address, error) {
	return ask(ctx, s, Network, region, func(c *gophercloud.ServiceClient) (Address, error) {
		return plain(floatingips.Create(ctx, c, floatingips.CreateOpts{FloatingNetworkID: external, PortID: port, Description: description}).Extract())
	})
}

func (s *Session) DeleteAddress(ctx context.Context, region, id string) error {
	return tell(ctx, s, Network, region, func(c *gophercloud.ServiceClient) error { return floatingips.Delete(ctx, c, part(id)).ExtractErr() })
}

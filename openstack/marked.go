package openstack

import (
	"context"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/attributestags"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/networks"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/subnets"
)

// Text is what can be written on a thing of the network service as it is made.
type Text struct{ Name, Description string }

// CreateNetworkAs makes a network that says from the start whose it is.
func (s *Session) CreateNetworkAs(ctx context.Context, region string, t Text) (NetworkInfo, error) {
	return ask(ctx, s, Network, region, func(c *gophercloud.ServiceClient) (NetworkInfo, error) {
		var out NetworkInfo
		err := networks.Create(ctx, c, networks.CreateOpts{Name: t.Name, Description: t.Description}).ExtractInto(&out)
		return out, err
	})
}

// CreateSubnetAs makes a subnet, whose gateway the cloud chooses when it is to
// have one.
func (s *Session) CreateSubnetAs(ctx context.Context, region, network string, t Text, cidr string, gateway bool, names []string) (SubnetInfo, error) {
	opts := subnets.CreateOpts{NetworkID: network, Name: t.Name, Description: t.Description, CIDR: cidr, IPVersion: gophercloud.IPv4, EnableDHCP: new(true), DNSNameservers: names}
	if !gateway {
		opts.GatewayIP = new("")
	}
	return ask(ctx, s, Network, region, func(c *gophercloud.ServiceClient) (SubnetInfo, error) {
		return plain(subnets.Create(ctx, c, opts).Extract())
	})
}

// TagAddress writes on a public address, where the cloud keeps no description.
func (s *Session) TagAddress(ctx context.Context, region, id string, tags []string) error {
	return tell(ctx, s, Network, region, func(c *gophercloud.ServiceClient) error {
		return attributestags.ReplaceAll(ctx, c, "floatingips", part(id), attributestags.ReplaceAllOpts{Tags: tags}).Err
	})
}

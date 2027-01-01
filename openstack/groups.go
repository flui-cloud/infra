package openstack

import (
	"context"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/security/groups"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/security/rules"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"
	"github.com/gophercloud/gophercloud/v2/pagination"
)

type (
	Group     = groups.SecGroup
	GroupRule = rules.SecGroupRule
)

// GuardedPort is a port, and whether security groups work on it.
type GuardedPort struct {
	Port
	Guarded
}

func (s *Session) Groups(ctx context.Context, region string) ([]Group, error) {
	return list(ctx, s, Network, region, groups.ExtractGroups, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		return groups.List(c, groups.ListOpts{Marker: marker})
	})
}

func (s *Session) Group(ctx context.Context, region, id string) (Group, error) {
	return ask(ctx, s, Network, region, func(c *gophercloud.ServiceClient) (Group, error) {
		return plain(groups.Get(ctx, c, part(id)).Extract())
	})
}

func (s *Session) CreateGroup(ctx context.Context, region string, t Text) (Group, error) {
	return ask(ctx, s, Network, region, func(c *gophercloud.ServiceClient) (Group, error) {
		return plain(groups.Create(ctx, c, groups.CreateOpts{Name: t.Name, Description: t.Description}).Extract())
	})
}

func (s *Session) DeleteGroup(ctx context.Context, region, id string) error {
	return tell(ctx, s, Network, region, func(c *gophercloud.ServiceClient) error { return groups.Delete(ctx, c, part(id)).ExtractErr() })
}

// Let adds to a group a rule that lets everything through in one direction.
func (s *Session) Let(ctx context.Context, region, group, direction, family string) error {
	return tell(ctx, s, Network, region, func(c *gophercloud.ServiceClient) error {
		return rules.Create(ctx, c, rules.CreateOpts{SecGroupID: group, Direction: rules.RuleDirection(direction), EtherType: rules.RuleEtherType(family)}).Err
	})
}

// PortsOf are the ports of a server, or of everything in the region without one.
func (s *Session) PortsOf(ctx context.Context, region, server string) ([]GuardedPort, error) {
	return list(ctx, s, Network, region, func(p pagination.Page) ([]GuardedPort, error) {
		var out []GuardedPort
		return out, ports.ExtractPortsInto(p, &out)
	}, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		return ports.List(c, ports.ListOpts{DeviceID: server, Marker: marker})
	})
}

// SetGroups says which groups a port has.
func (s *Session) SetGroups(ctx context.Context, region, port string, all []string) error {
	return tell(ctx, s, Network, region, func(c *gophercloud.ServiceClient) error {
		return ports.Update(ctx, c, part(port), ports.UpdateOpts{SecurityGroups: &all}).Err
	})
}

package google

import (
	"context"

	"google.golang.org/api/compute/v1"
)

const pageSize = 500

func (a account) servers(ctx context.Context) ([]*compute.Instance, error) {
	out := []*compute.Instance{}
	err := a.Instances.AggregatedList(a.project).MaxResults(pageSize).Pages(ctx, func(p *compute.InstanceAggregatedList) error {
		for _, in := range p.Items {
			out = append(out, in.Instances...)
		}
		return whole(p.Unreachables)
	})
	return sorted(out, err, func(s *compute.Instance) string { return s.Name + s.Zone })
}

func (a account) disks(ctx context.Context) ([]*compute.Disk, error) {
	out := []*compute.Disk{}
	err := a.Disks.AggregatedList(a.project).MaxResults(pageSize).Pages(ctx, func(p *compute.DiskAggregatedList) error {
		for _, in := range p.Items {
			out = append(out, in.Disks...)
		}
		return whole(p.Unreachables)
	})
	return sorted(out, err, func(d *compute.Disk) string { return d.Name + d.Zone })
}

func (a account) addresses(ctx context.Context) ([]*compute.Address, error) {
	out := []*compute.Address{}
	err := a.Addresses.AggregatedList(a.project).MaxResults(pageSize).Pages(ctx, func(p *compute.AddressAggregatedList) error {
		for _, in := range p.Items {
			for _, at := range in.Addresses {
				if at.AddressType != "INTERNAL" && at.Region != "" {
					out = append(out, at)
				}
			}
		}
		return whole(p.Unreachables)
	})
	return sorted(out, err, func(at *compute.Address) string { return at.Name + at.Region })
}

func (a account) subnets(ctx context.Context) ([]*compute.Subnetwork, error) {
	out := []*compute.Subnetwork{}
	err := a.Subnetworks.AggregatedList(a.project).MaxResults(pageSize).Pages(ctx, func(p *compute.SubnetworkAggregatedList) error {
		for _, in := range p.Items {
			out = append(out, in.Subnetworks...)
		}
		return whole(p.Unreachables)
	})
	return sorted(out, err, func(s *compute.Subnetwork) string { return s.Name + s.Region })
}

// networks leaves out the one Google gives every project, with a part in every
// region.
func (a account) networks(ctx context.Context) ([]*compute.Network, error) {
	out := []*compute.Network{}
	err := a.Networks.List(a.project).MaxResults(pageSize).Pages(ctx, func(p *compute.NetworkList) error {
		for _, n := range p.Items {
			if !n.AutoCreateSubnetworks && n.IPv4Range == "" {
				out = append(out, n)
			}
		}
		return nil
	})
	return sorted(out, err, func(n *compute.Network) string { return n.Name })
}

func (a account) walls(ctx context.Context) ([]*compute.Firewall, error) {
	out := []*compute.Firewall{}
	err := a.Firewalls.List(a.project).MaxResults(pageSize).Pages(ctx, func(p *compute.FirewallList) error {
		out = append(out, p.Items...)
		return nil
	})
	return sorted(out, err, func(f *compute.Firewall) string { return f.Name })
}

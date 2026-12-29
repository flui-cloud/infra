package oracle

import (
	"cmp"
	"context"
	"slices"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/protocol"
)

const pageSize = 500

// listed reads all the pages of a list and leaves out what is only remembered:
// Oracle goes on showing for hours what was deleted. It answers "not found"
// to who may not look, which must not read as "nothing there".
func listed[T any](gone func(T) bool, ask func(page *string) (items []T, next *string, err error)) ([]T, error) {
	out := []T{}
	var page *string
	for {
		items, next, err := ask(page)
		if err = said(err); protocol.Is(err, protocol.NotFound) {
			return nil, protocol.Errorf(protocol.PermissionDenied, noPolicy).From(hiddenOrGone, "")
		}
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if next == nil || *next == "" {
			return slices.DeleteFunc(out, gone), nil
		}
		page = next
	}
}

func value[T any](p *T) T {
	var none T
	if p == nil {
		return none
	}
	return *p
}

func (r region) servers(ctx context.Context) ([]core.Instance, error) {
	return listed(func(i core.Instance) bool { return i.LifecycleState == core.InstanceLifecycleStateTerminated }, func(page *string) ([]core.Instance, *string, error) {
		out, err := r.compute.ListInstances(ctx, core.ListInstancesRequest{CompartmentId: &r.compartment, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
}

// plugs are the network cards of the servers.
func (r region) plugs(ctx context.Context, server *string) ([]core.VnicAttachment, error) {
	return listed(func(p core.VnicAttachment) bool {
		return p.LifecycleState == core.VnicAttachmentLifecycleStateDetached || p.VnicId == nil
	}, func(page *string) ([]core.VnicAttachment, *string, error) {
		out, err := r.compute.ListVnicAttachments(ctx, core.ListVnicAttachmentsRequest{CompartmentId: &r.compartment, InstanceId: server, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
}

func (r region) joins(ctx context.Context) ([]core.VolumeAttachment, error) {
	return listed(func(j core.VolumeAttachment) bool {
		return j.GetLifecycleState() == core.VolumeAttachmentLifecycleStateDetached
	}, func(page *string) ([]core.VolumeAttachment, *string, error) {
		out, err := r.compute.ListVolumeAttachments(ctx, core.ListVolumeAttachmentsRequest{CompartmentId: &r.compartment, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
}

func (r region) volumes(ctx context.Context) ([]core.Volume, error) {
	return listed(func(v core.Volume) bool { return v.LifecycleState == core.VolumeLifecycleStateTerminated }, func(page *string) ([]core.Volume, *string, error) {
		out, err := r.storage.ListVolumes(ctx, core.ListVolumesRequest{CompartmentId: &r.compartment, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
}

// addresses are the ones that stay when a server goes.
func (r region) addresses(ctx context.Context) ([]core.PublicIp, error) {
	return listed(func(p core.PublicIp) bool { return p.LifecycleState == core.PublicIpLifecycleStateTerminated }, func(page *string) ([]core.PublicIp, *string, error) {
		out, err := r.network.ListPublicIps(ctx, core.ListPublicIpsRequest{CompartmentId: &r.compartment, Scope: core.ListPublicIpsScopeRegion,
			Lifetime: core.ListPublicIpsLifetimeReserved, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
}

func (r region) walls(ctx context.Context) ([]core.NetworkSecurityGroup, error) {
	return listed(func(g core.NetworkSecurityGroup) bool {
		return g.LifecycleState == core.NetworkSecurityGroupLifecycleStateTerminated
	}, func(page *string) ([]core.NetworkSecurityGroup, *string, error) {
		out, err := r.network.ListNetworkSecurityGroups(ctx, core.ListNetworkSecurityGroupsRequest{CompartmentId: &r.compartment, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
}

// ofWall reads what belongs to a firewall. One that went in the meantime has
// nothing.
func ofWall[T any](ctx context.Context, r region, wall string, ask func(page *string) ([]T, *string, error)) ([]T, error) {
	out, err := listed(func(T) bool { return false }, ask)
	if code(err) != hiddenOrGone {
		return out, err
	}
	all, worse := r.walls(ctx)
	if worse != nil || slices.ContainsFunc(all, func(g core.NetworkSecurityGroup) bool { return value(g.Id) == wall }) {
		return nil, err
	}
	return nil, nil
}

func (r region) rules(ctx context.Context, wall string) ([]core.SecurityRule, error) {
	return ofWall(ctx, r, wall, func(page *string) ([]core.SecurityRule, *string, error) {
		out, err := r.network.ListNetworkSecurityGroupSecurityRules(ctx, core.ListNetworkSecurityGroupSecurityRulesRequest{NetworkSecurityGroupId: &wall, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
}

// behind are the network cards a firewall protects, each with its server.
func (r region) behind(ctx context.Context, wall string) ([]core.NetworkSecurityGroupVnic, error) {
	return ofWall(ctx, r, wall, func(page *string) ([]core.NetworkSecurityGroupVnic, *string, error) {
		out, err := r.network.ListNetworkSecurityGroupVnics(ctx, core.ListNetworkSecurityGroupVnicsRequest{NetworkSecurityGroupId: &wall, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
}

func (r region) subnets(ctx context.Context) ([]core.Subnet, error) {
	return listed(func(s core.Subnet) bool { return s.LifecycleState == core.SubnetLifecycleStateTerminated }, func(page *string) ([]core.Subnet, *string, error) {
		out, err := r.network.ListSubnets(ctx, core.ListSubnetsRequest{CompartmentId: &r.compartment, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
}

func (r region) gateways(ctx context.Context) ([]core.InternetGateway, error) {
	return listed(func(g core.InternetGateway) bool {
		return g.LifecycleState == core.InternetGatewayLifecycleStateTerminated
	}, func(page *string) ([]core.InternetGateway, *string, error) {
		out, err := r.network.ListInternetGateways(ctx, core.ListInternetGatewaysRequest{CompartmentId: &r.compartment, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
}

func (r region) networks(ctx context.Context) ([]core.Vcn, error) {
	return listed(func(v core.Vcn) bool { return v.LifecycleState == core.VcnLifecycleStateTerminated }, func(page *string) ([]core.Vcn, *string, error) {
		out, err := r.network.ListVcns(ctx, core.ListVcnsRequest{CompartmentId: &r.compartment, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
}

// images are the ones of Oracle that a kind of machine can start from, newest
// first.
func (r region) images(ctx context.Context, version, shape string) ([]core.Image, error) {
	out, err := listed(func(i core.Image) bool { return i.LifecycleState != core.ImageLifecycleStateAvailable }, func(page *string) ([]core.Image, *string, error) {
		out, err := r.compute.ListImages(ctx, core.ListImagesRequest{CompartmentId: &r.compartment, OperatingSystem: new("Canonical Ubuntu"), OperatingSystemVersion: &version,
			Shape: &shape, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
	slices.SortStableFunc(out, func(x, y core.Image) int {
		if x.TimeCreated == nil || y.TimeCreated == nil {
			return cmp.Compare(value(y.DisplayName), value(x.DisplayName))
		}
		return y.TimeCreated.Compare(x.TimeCreated.Time)
	})
	return out, err
}

func (r region) shapes(ctx context.Context, zone string) ([]core.Shape, error) {
	return listed(func(core.Shape) bool { return false }, func(page *string) ([]core.Shape, *string, error) {
		out, err := r.compute.ListShapes(ctx, core.ListShapesRequest{CompartmentId: &r.compartment, AvailabilityDomain: &zone, Limit: new(pageSize), Page: page})
		return out.Items, out.OpcNextPage, err
	})
}

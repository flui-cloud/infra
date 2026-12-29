package oracle

import (
	"context"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
)

func (a account) server(ctx context.Context, ref contract.Ref) (core.Instance, region, error) {
	return where(ctx, a, ref, "server", func(ctx context.Context, r region) ([]core.Instance, error) { return r.servers(ctx) }, func(i core.Instance) *string { return i.Id })
}

func (a account) volume(ctx context.Context, ref contract.Ref) (core.Volume, region, error) {
	return where(ctx, a, ref, "volume", func(ctx context.Context, r region) ([]core.Volume, error) { return r.volumes(ctx) }, func(v core.Volume) *string { return v.Id })
}

func (a account) address(ctx context.Context, ref contract.Ref) (core.PublicIp, region, error) {
	return where(ctx, a, ref, "fixed address", func(ctx context.Context, r region) ([]core.PublicIp, error) { return r.addresses(ctx) }, func(p core.PublicIp) *string { return p.Id })
}

func (a account) wall(ctx context.Context, ref contract.Ref) (core.NetworkSecurityGroup, region, error) {
	return where(ctx, a, ref, "firewall", func(ctx context.Context, r region) ([]core.NetworkSecurityGroup, error) { return r.walls(ctx) }, func(g core.NetworkSecurityGroup) *string { return g.Id })
}

func (a account) network(ctx context.Context, ref contract.Ref) (core.Vcn, region, error) {
	return where(ctx, a, ref, "network", func(ctx context.Context, r region) ([]core.Vcn, error) { return r.networks(ctx) }, func(v core.Vcn) *string { return v.Id })
}

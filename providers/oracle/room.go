package oracle

import (
	"context"
	"slices"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// reportSize is how many machines Oracle takes in one report. It is written
// nowhere: found on 2026-12-30.
const reportSize = 10

// room are the machines there is a place for right now, by id. Oracle tells
// only who may look at the whole account: known is false for the others.
func (a account) room(ctx context.Context, has opened, only string) (out map[string]bool, known bool, err error) {
	r, err := a.in(has.name)
	if err != nil {
		return nil, false, err
	}
	here, err := a.offers(ctx, has)
	if err != nil {
		return nil, false, err
	}
	zones := slices.DeleteFunc(has.zoneIDs(), func(z string) bool { return only != "" && z != only })
	found, err := module.Everywhere(ctx, zones, func(ctx context.Context, zone string) ([]string, error) {
		return a.places(ctx, r, has.zones[zone], slices.DeleteFunc(profiles(), func(p profile) bool { return !slices.Contains(here[p.shape], zone) }))
	})
	if protocol.Is(err, protocol.NotFound) || protocol.Is(err, protocol.PermissionDenied) {
		return nil, false, nil
	}
	out = map[string]bool{}
	for _, id := range slices.Concat(found...) {
		out[id] = true
	}
	return out, err == nil, err
}

func (a account) places(ctx context.Context, r region, zone string, all []profile) ([]string, error) {
	parts := slices.Collect(slices.Chunk(all, reportSize))
	found := make([][]string, len(parts))
	reads := []func(ctx context.Context) error{}
	for i, part := range parts {
		reads = append(reads, module.Into(&found[i], func(ctx context.Context) ([]string, error) { return a.report(ctx, r, zone, part) }))
	}
	err := module.Together(ctx, reads...)
	return slices.Concat(found...), err
}

func (a account) report(ctx context.Context, r region, zone string, part []profile) ([]string, error) {
	ask, out := []core.CreateCapacityReportShapeAvailabilityDetails{}, []string{}
	for _, one := range part {
		ask = append(ask, core.CreateCapacityReportShapeAvailabilityDetails{InstanceShape: &one.shape,
			InstanceShapeConfig: &core.CapacityReportInstanceShapeConfig{Ocpus: new(float32(one.cores())), MemoryInGBs: new(float32(one.memory))}})
	}
	answer, err := r.compute.CreateComputeCapacityReport(ctx, core.CreateComputeCapacityReportRequest{CreateComputeCapacityReportDetails: core.CreateComputeCapacityReportDetails{
		CompartmentId: &a.tenancy, AvailabilityDomain: &zone, ShapeAvailabilities: ask}})
	for _, one := range answer.ShapeAvailabilities {
		if one.AvailabilityStatus == core.CapacityReportShapeAvailabilityAvailabilityStatusAvailable && one.InstanceShapeConfig != nil {
			out = append(out, named(value(one.InstanceShape), value(one.InstanceShapeConfig.Ocpus), value(one.InstanceShapeConfig.MemoryInGBs)))
		}
	}
	return out, said(err)
}

package hetzner

import (
	"context"
	"net/url"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

func listZones(ctx context.Context, c *protocol.Connection, _ module.None) (contract.DNSZonesResult, error) {
	out := contract.DNSZonesResult{Zones: []contract.DNSZone{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	zones, err := h.Zone.All(ctx)
	found, err := all(ctx, zones, err)
	for _, z := range found {
		out.Zones = append(out.Zones, contract.DNSZone{Ref: contract.Ref{ID: id(z.ID)}, Name: z.Name, TTL: z.TTL, Records: z.RecordCount, Status: string(z.Status)})
	}
	return out, err
}

// Hetzner keeps the values of one name and type together, with one set of
// labels. A record is one value of such a set.
func listRecords(ctx context.Context, c *protocol.Connection, p contract.DNSRecordsParams) (contract.DNSRecordsResult, error) {
	out := contract.DNSRecordsResult{Records: []contract.DNSRecord{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	if p.Zone == "" {
		return out, protocol.Invalid("zone", "Say which domain to read.")
	}
	opts := hcloud.ZoneRRSetListOpts{Name: p.Name}
	if p.Type != "" {
		opts.Type = []hcloud.ZoneRRSetType{hcloud.ZoneRRSetType(p.Type)}
	}
	zone := &hcloud.Zone{Name: url.PathEscape(p.Zone)}
	sets, err := h.Zone.AllRRSetsWithOpts(ctx, zone, opts)
	found, err := all(ctx, sets, err)
	for _, set := range found {
		for _, r := range set.Records {
			out.Records = append(out.Records, record(p.Zone, set, r.Value))
		}
	}
	return out, err
}

func record(zone string, set *hcloud.ZoneRRSet, value string) contract.DNSRecord {
	kind := string(set.Type)
	return contract.DNSRecord{ID: module.DNSRecordID(set.Name, kind, value), Zone: zone, Name: set.Name, Type: kind,
		Value: value, TTL: seconds(set), Labels: labels(set.Labels)}
}

func storageLocations(context.Context, *protocol.Connection, module.None) (contract.StorageLocationsResult, error) {
	out := contract.StorageLocationsResult{Locations: []contract.StorageLocation{}}
	for _, l := range places {
		if l.region == europe {
			out.Locations = append(out.Locations, contract.StorageLocation{ID: l.id, Name: l.city, Endpoint: "https://" + l.id + ".your-objectstorage.com"})
		}
	}
	return out, nil
}

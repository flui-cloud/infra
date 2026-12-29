package hetzner

import (
	"context"
	"net/url"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

type zone struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	TTL     int    `json:"ttl"`
	Records int    `json:"record_count"`
	Status  string `json:"status"`
}

func listZones(ctx context.Context, c *protocol.Connection, _ module.None) (contract.DNSZonesResult, error) {
	out := contract.DNSZonesResult{Zones: []contract.DNSZone{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := all[zone](ctx, h, "/zones", "zones", nil)
	for _, z := range found {
		out.Zones = append(out.Zones, contract.DNSZone{Ref: contract.Ref{ID: id(z.ID)}, Name: z.Name, TTL: z.TTL, Records: z.Records, Status: z.Status})
	}
	return out, err
}

// Hetzner keeps the values of one name and type together, with one set of
// labels. A record is one value of such a set.
type recordSet struct {
	Name    string          `json:"name"`
	Type    string          `json:"type"`
	TTL     *int            `json:"ttl"`
	Labels  contract.Labels `json:"labels"`
	Records []struct {
		Value string `json:"value"`
	} `json:"records"`
}

func listRecords(ctx context.Context, c *protocol.Connection, p contract.DNSRecordsParams) (contract.DNSRecordsResult, error) {
	out := contract.DNSRecordsResult{Records: []contract.DNSRecord{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	if p.Zone == "" {
		return out, protocol.Invalid("zone", "Say which domain to read.")
	}
	query := url.Values{}
	if p.Name != "" {
		query.Set("name", p.Name)
	}
	if p.Type != "" {
		query.Set("type", p.Type)
	}
	found, err := all[recordSet](ctx, h, "/zones/"+url.PathEscape(p.Zone)+"/rrsets", "rrsets", query)
	for _, set := range found {
		for _, r := range set.Records {
			record := contract.DNSRecord{ID: set.Name + "/" + set.Type + ":" + r.Value, Zone: p.Zone, Name: set.Name, Type: set.Type,
				Value: r.Value, Labels: labels(set.Labels)}
			if set.TTL != nil {
				record.TTL = *set.TTL
			}
			out.Records = append(out.Records, record)
		}
	}
	return out, err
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

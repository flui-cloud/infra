package fake

import (
	"context"
	"slices"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

func zones(context.Context, *protocol.Connection, module.None) (contract.DNSZonesResult, error) {
	return contract.DNSZonesResult{Zones: []contract.DNSZone{{Ref: contract.Ref{ID: "zone-1"}, Name: "example.com", TTL: 300, Status: "active"}}}, nil
}

func toRecord(o object) contract.DNSRecord {
	return contract.DNSRecord{ID: o.ID, Zone: o.text("zone"), Name: o.Name, Type: o.text("type"), Value: o.text("value"), TTL: o.number("ttl"), Labels: labelsOf(o)}
}

func fromRecord(r contract.DNSRecord) object {
	return object{Name: r.Name, Labels: r.Labels, Props: map[string]any{"zone": r.Zone, "type": r.Type, "value": r.Value, "ttl": r.TTL}}
}

func recordsOf(ctx context.Context, c client, p contract.DNSRecordsParams) ([]object, error) {
	found, err := c.list(ctx, records)
	return slices.DeleteFunc(found, func(o object) bool {
		return o.text("zone") != p.Zone || p.Name != "" && o.Name != p.Name || p.Type != "" && o.text("type") != p.Type
	}), err
}

func listRecords(ctx context.Context, conn *protocol.Connection, p contract.DNSRecordsParams) (contract.DNSRecordsResult, error) {
	c, err := open(conn)
	if err != nil {
		return contract.DNSRecordsResult{}, err
	}
	found, err := recordsOf(ctx, c, p)
	return contract.DNSRecordsResult{Records: convert(found, toRecord)}, err
}

// setRecords adds what is missing before it removes what is not wanted, so the
// name never stops answering.
func setRecords(ctx context.Context, conn *protocol.Connection, p contract.SetDNSParams) (contract.DNSRecordsResult, error) {
	where := contract.DNSRecordsParams{Zone: p.Zone, Name: p.Name, Type: p.Type}
	c, err := open(conn)
	if err != nil {
		return contract.DNSRecordsResult{}, err
	}
	found, err := recordsOf(ctx, c, where)
	if err != nil {
		return contract.DNSRecordsResult{}, err
	}
	for _, value := range p.Values {
		if !slices.ContainsFunc(found, func(o object) bool { return o.text("value") == value }) {
			r := contract.DNSRecord{Zone: p.Zone, Name: p.Name, Type: p.Type, Value: value, TTL: p.TTL, Labels: p.Labels}
			if _, err := c.create(ctx, records, fromRecord(r)); err != nil {
				return contract.DNSRecordsResult{}, err
			}
		}
	}
	for _, o := range found {
		if !slices.Contains(p.Values, o.text("value")) {
			if err := c.remove(ctx, records, o.ID); err != nil && !protocol.Is(err, protocol.NotFound) {
				return contract.DNSRecordsResult{}, err
			}
		}
	}
	return listRecords(ctx, conn, where)
}

func createRecord(ctx context.Context, conn *protocol.Connection, p contract.DNSRecordParams) (contract.DNSRecord, error) {
	c, err := open(conn)
	if err != nil {
		return contract.DNSRecord{}, err
	}
	o, err := c.create(ctx, records, fromRecord(p.Record))
	return toRecord(o), err
}

func updateRecord(ctx context.Context, conn *protocol.Connection, p contract.DNSRecordParams) (contract.DNSRecord, error) {
	c, err := open(conn)
	if err != nil {
		return contract.DNSRecord{}, err
	}
	if err := c.patch(ctx, records, p.Record.ID, fromRecord(p.Record)); err != nil {
		return contract.DNSRecord{}, err
	}
	o, err := c.get(ctx, records, p.Record.ID)
	return toRecord(o), err
}

func deleteRecord(ctx context.Context, conn *protocol.Connection, p contract.DNSRecordParams) (module.None, error) {
	return module.None{}, forget(ctx, conn, records, p.Record.ID)
}

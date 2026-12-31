package hetzner

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// setRecords overwrites the values in place, so the name never stops answering.
func setRecords(ctx context.Context, c *protocol.Connection, p contract.SetDNSParams) (contract.DNSRecordsResult, error) {
	out := contract.DNSRecordsResult{Records: []contract.DNSRecord{}}
	values, err := wanted(p)
	if err != nil {
		return out, err
	}
	t, err := target(c, p.Zone, p.Name, p.Type)
	if err != nil {
		return out, err
	}
	err = t.change(ctx, func(set *hcloud.ZoneRRSet) error {
		if set == nil {
			return t.create(ctx, values, p.TTL, p.Labels)
		}
		if !slices.Equal(stored(set), values) {
			if err := t.overwrite(ctx, values...); err != nil {
				return err
			}
		}
		if err := t.retime(ctx, set, p.TTL); err != nil {
			return err
		}
		return t.label(ctx, set, p.Labels)
	})
	if err != nil {
		return out, err
	}
	set, err := t.read(ctx)
	if set != nil {
		for _, r := range set.Records {
			out.Records = append(out.Records, record(t.zone, set, r.Value))
		}
	}
	return out, err
}

func wanted(p contract.SetDNSParams) ([]string, error) {
	values := []string{}
	for _, v := range p.Values {
		if strings.TrimSpace(v) == "" {
			return nil, protocol.Invalid("values", "A value cannot be empty.")
		}
		values = append(values, quoted(p.Type, v))
	}
	slices.Sort(values)
	if values = slices.Compact(values); len(values) == 0 {
		return nil, protocol.Invalid("values", "Say at least one value for %s. To remove a name, delete its records.", p.Name)
	}
	return values, nil
}

func createRecord(ctx context.Context, c *protocol.Connection, p contract.DNSRecordParams) (contract.DNSRecord, error) {
	r := p.Record
	t, err := writing(c, r)
	if err != nil {
		return contract.DNSRecord{}, err
	}
	return t.ensure(ctx, r.Value, r.TTL, r.Labels)
}

// updateRecord adds the new value before it takes the old one away, and never
// rewrites the other values of the name.
func updateRecord(ctx context.Context, c *protocol.Connection, p contract.DNSRecordParams) (contract.DNSRecord, error) {
	r, none := p.Record, contract.DNSRecord{}
	name, kind, old, err := parts(r.ID)
	if err != nil {
		return none, err
	}
	t, err := writing(c, r)
	if err != nil {
		return none, err
	}
	if name != r.Name || kind != r.Type {
		from, err := target(c, r.Zone, name, kind)
		if err != nil {
			return none, err
		}
		return from.move(ctx, old, t, r)
	}
	err = t.change(ctx, func(set *hcloud.ZoneRRSet) error {
		if set == nil {
			return t.create(ctx, []string{quoted(kind, r.Value)}, r.TTL, r.Labels)
		}
		if err := t.label(ctx, set, r.Labels); err != nil {
			return err
		}
		if err := t.replace(ctx, set, old, r); err != nil {
			return err
		}
		return t.retime(ctx, set, r.TTL)
	})
	if err != nil {
		return none, err
	}
	return t.answer(ctx, r.Value)
}

// move takes a value from one name or type to another.
func (t rrset) move(ctx context.Context, old string, to rrset, r contract.DNSRecord) (contract.DNSRecord, error) {
	// Another type of the same name may forbid the new one, as a CNAME does.
	if t.name == to.name {
		if err := t.remove(ctx, old); err != nil {
			return contract.DNSRecord{}, err
		}
		return to.ensure(ctx, r.Value, r.TTL, r.Labels)
	}
	made, err := to.ensure(ctx, r.Value, r.TTL, r.Labels)
	if err != nil {
		return contract.DNSRecord{}, err
	}
	return made, t.remove(ctx, old)
}

func (t rrset) replace(ctx context.Context, set *hcloud.ZoneRRSet, old string, r contract.DNSRecord) error {
	value := quoted(string(set.Type), r.Value)
	_, there := held(set, r.Value)
	// A CNAME holds one value, so there is no other one to keep.
	if set.Type == hcloud.ZoneRRSetTypeCNAME {
		if there {
			return nil
		}
		return t.overwrite(ctx, value)
	}
	if !there {
		if err := t.add(ctx, set, value, r.Labels); err != nil {
			return err
		}
	}
	if before, was := held(set, old); was && before != value {
		return t.drop(ctx, before)
	}
	return nil
}

func deleteRecord(ctx context.Context, c *protocol.Connection, p contract.DNSRecordParams) (module.None, error) {
	name, kind, value, err := parts(p.Record.ID)
	if err != nil {
		return module.None{}, err
	}
	t, err := target(c, p.Record.Zone, name, kind)
	if err != nil {
		return module.None{}, err
	}
	return module.None{}, t.remove(ctx, value)
}

func writing(c *protocol.Connection, r contract.DNSRecord) (rrset, error) {
	if strings.TrimSpace(r.Value) == "" {
		return rrset{}, protocol.Invalid("value", "A value cannot be empty.")
	}
	return target(c, r.Zone, r.Name, r.Type)
}

// parts reads an id as dns.records builds it: name/TYPE:value.
func parts(recordID string) (name, kind, value string, err error) {
	name, rest, _ := strings.Cut(recordID, "/")
	kind, value, _ = strings.Cut(rest, ":")
	if name == "" || kind == "" || value == "" {
		err = protocol.Invalid("id", "This is not the id of a record.")
	}
	return name, kind, value, err
}

func (t rrset) ensure(ctx context.Context, value string, ttl int, labels contract.Labels) (contract.DNSRecord, error) {
	err := t.change(ctx, func(set *hcloud.ZoneRRSet) error {
		if set == nil {
			return t.create(ctx, []string{quoted(string(t.kind), value)}, ttl, labels)
		}
		if _, there := held(set, value); there {
			return nil
		}
		// Labelled first: a call repeated after a failure then finds the value
		// only once it carries its labels.
		if err := t.label(ctx, set, labels); err != nil {
			return err
		}
		return t.add(ctx, set, quoted(string(t.kind), value), labels)
	})
	if err != nil {
		return contract.DNSRecord{}, err
	}
	return t.answer(ctx, value)
}

func (t rrset) remove(ctx context.Context, value string) error {
	return t.change(ctx, func(set *hcloud.ZoneRRSet) error {
		if set == nil {
			return nil
		}
		if stored, there := held(set, value); there {
			return t.drop(ctx, stored)
		}
		return nil
	})
}

func (t rrset) answer(ctx context.Context, value string) (contract.DNSRecord, error) {
	set, err := t.read(ctx)
	if err != nil {
		return contract.DNSRecord{}, err
	}
	if set != nil {
		if stored, there := held(set, value); there {
			return record(t.zone, set, stored), nil
		}
	}
	e := protocol.Errorf(protocol.Conflict, "The record %s was changed by someone else while it was being written.", t.name)
	e.Retryable = true
	return contract.DNSRecord{}, e
}

// add creates the set again if its last value was removed meanwhile, without
// labels, so they are looked at once more.
func (t rrset) add(ctx context.Context, set *hcloud.ZoneRRSet, value string, labels contract.Labels) error {
	action, _, err := t.h.Zone.AddRRSetRecords(ctx, t.handle(), hcloud.ZoneRRSetAddRecordsOpts{
		Records: []hcloud.ZoneRRSetRecord{{Value: value}}, TTL: set.TTL})
	if err := t.done(ctx, action, err); err != nil || len(labels) == 0 {
		return err
	}
	now, err := t.read(ctx)
	if err != nil || now == nil || maps.Equal(now.Labels, labels) {
		return err
	}
	return t.label(ctx, now, labels)
}

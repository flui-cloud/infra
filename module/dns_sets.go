package module

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// DNSSet is what one name holds of one type. The domain itself is named @.
type DNSSet struct {
	Name, Type string
	Values     []string
	TTL        int
}

// Same says whether putting one in the place of the other changes nothing.
func (s DNSSet) Same(o DNSSet) bool {
	return slices.Equal(slices.Sorted(slices.Values(s.Values)), slices.Sorted(slices.Values(o.Values))) && (s.TTL == o.TTL || len(s.Values) == 0)
}

// DNSKeeper is one domain at a provider.
type DNSKeeper interface {
	// Sets are all of them, or those of one name, of one type.
	Sets(ctx context.Context, name, kind string) ([]DNSSet, error)
	// Change puts what next makes of a set in its place and answers what is
	// there after. Without values the name is removed. When another writer got
	// there first it starts over, so next can run many times.
	Change(ctx context.Context, name, kind string, next func(DNSSet) DNSSet) (DNSSet, error)
}

// DNSOpener finds a domain in the account of a connection. One that would need
// a call only for that can leave it to the keeper to say there is none.
type DNSOpener func(ctx context.Context, c *protocol.Connection, zone string) (DNSKeeper, error)

// dnsTries is how often a change starts over because another writer got there
// first; the time of the request ends it sooner.
const dnsTries = 20

// SwapDNS is Change for a provider that puts one set in the place of another
// and refuses when the one there is not the one that was read. put says whether
// that is why it failed: a call nobody answered is never made again.
func SwapDNS(ctx context.Context, pause time.Duration, next func(DNSSet) DNSSet, read func() (DNSSet, error), put func(DNSSet) (overtaken bool, err error)) (DNSSet, error) {
	for n := 1; ; n++ {
		now, err := read()
		if err != nil {
			return DNSSet{}, err
		}
		after := next(now)
		if now.Same(after) {
			return now, nil
		}
		overtaken, err := Patiently(ctx, func() (bool, error) { return put(after) })
		if err == nil {
			return after, nil
		}
		if n == dnsTries || !overtaken {
			return now, err
		}
		select {
		case <-ctx.Done():
			return now, ctx.Err()
		case <-time.After(time.Duration(min(n, 10)) * pause):
		}
	}
}

// WrittenDNS makes what next answers as most providers give it back, so that the
// same values are not written twice.
func WrittenDNS(next func(DNSSet) DNSSet) func(DNSSet) DNSSet {
	return func(now DNSSet) DNSSet {
		after := next(now)
		after.Values = slices.Clone(after.Values)
		for i, v := range after.Values {
			after.Values[i] = DNSWritten(after.Type, v)
		}
		return after
	}
}

// DNSMethods are the ones on records, for a provider that says how one set is
// read and changed. ttl is how long an answer lasts when nobody said.
func DNSMethods(open DNSOpener, ttl int) map[string]protocol.Handler {
	d := dnsMethods{open, ttl}
	return map[string]protocol.Handler{
		"dns.records": Answer(d.list), "dns.set": Answer(d.set),
		"dns.create": Answer(d.create), "dns.update": Answer(d.update), "dns.delete": Answer(d.delete),
	}
}

type dnsMethods struct {
	find DNSOpener
	ttl  int
}

// plainZone is the name of a domain as every provider lists it.
func plainZone(zone string) string { return strings.ToLower(strings.TrimSuffix(zone, ".")) }

func (d dnsMethods) open(ctx context.Context, c *protocol.Connection, zone string) (DNSKeeper, error) {
	zone = plainZone(zone)
	if zone == "" {
		return nil, protocol.Invalid("zone", "Say which domain to use.")
	}
	if !dnsName.MatchString(zone) || strings.Contains(zone, "..") {
		return nil, protocol.Invalid("zone", "This is not the name of a domain.")
	}
	return d.find(ctx, c, zone)
}

func (d dnsMethods) writing(ctx context.Context, c *protocol.Connection, r contract.DNSRecord) (DNSKeeper, error) {
	if strings.TrimSpace(r.Value) == "" {
		return nil, protocol.Invalid("value", "A value cannot be empty.")
	}
	if err := DNSTarget(r.Zone, r.Name, r.Type); err != nil {
		return nil, err
	}
	return d.open(ctx, c, r.Zone)
}

func recordsOf(zone string, s DNSSet) []contract.DNSRecord {
	out := []contract.DNSRecord{}
	for _, v := range s.Values {
		out = append(out, contract.DNSRecord{ID: DNSRecordID(s.Name, s.Type, v), Zone: plainZone(zone), Name: s.Name, Type: s.Type, Value: v, TTL: s.TTL})
	}
	return out
}

func (d dnsMethods) list(ctx context.Context, c *protocol.Connection, p contract.DNSRecordsParams) (contract.DNSRecordsResult, error) {
	out := contract.DNSRecordsResult{Records: []contract.DNSRecord{}}
	k, err := d.open(ctx, c, p.Zone)
	if err != nil {
		return out, err
	}
	sets, err := k.Sets(ctx, strings.ToLower(p.Name), p.Type)
	for _, s := range sets {
		out.Records = append(out.Records, recordsOf(p.Zone, s)...)
	}
	return out, err
}

func (d dnsMethods) set(ctx context.Context, c *protocol.Connection, p contract.SetDNSParams) (contract.DNSRecordsResult, error) {
	out := contract.DNSRecordsResult{Records: []contract.DNSRecord{}}
	values, err := DNSValues(p)
	if err == nil {
		err = DNSTarget(p.Zone, p.Name, p.Type)
	}
	if err != nil {
		return out, err
	}
	k, err := d.open(ctx, c, p.Zone)
	if err != nil {
		return out, err
	}
	s, err := k.Change(ctx, strings.ToLower(p.Name), p.Type, func(s DNSSet) DNSSet {
		kept := []string{}
		for _, v := range values {
			if stored, there := DNSHeld(s.Values, p.Type, v); there {
				v = stored
			}
			if !slices.Contains(kept, v) {
				kept = append(kept, v)
			}
		}
		s.Values, s.TTL = kept, d.lasting(p.TTL, s)
		return s
	})
	if err != nil {
		return out, err
	}
	out.Records = append(out.Records, recordsOf(p.Zone, s)...)
	return out, nil
}

func (d dnsMethods) lasting(asked int, s DNSSet) int {
	switch {
	case asked > 0:
		return asked
	case s.TTL > 0:
		return s.TTL
	}
	return d.ttl
}

func (d dnsMethods) create(ctx context.Context, c *protocol.Connection, p contract.DNSRecordParams) (contract.DNSRecord, error) {
	k, err := d.writing(ctx, c, p.Record)
	if err != nil {
		return contract.DNSRecord{}, err
	}
	return d.ensure(ctx, k, p.Record)
}

// ensure adds a value beside the ones the name holds, whose time it keeps.
func (d dnsMethods) ensure(ctx context.Context, k DNSKeeper, r contract.DNSRecord) (contract.DNSRecord, error) {
	return holding(ctx, k, r, func(s DNSSet) DNSSet {
		if _, there := DNSHeld(s.Values, r.Type, r.Value); there {
			return s
		}
		if len(s.Values) == 0 {
			s.TTL = d.lasting(r.TTL, DNSSet{})
		}
		s.Values = append(s.Values, DNSValue(r.Type, r.Value))
		return s
	})
}

// holding makes a change after which the name holds the value of r, and
// answers that one.
func holding(ctx context.Context, k DNSKeeper, r contract.DNSRecord, next func(DNSSet) DNSSet) (contract.DNSRecord, error) {
	s, err := k.Change(ctx, strings.ToLower(r.Name), r.Type, next)
	if err != nil {
		return contract.DNSRecord{}, err
	}
	stored, there := DNSHeld(s.Values, r.Type, r.Value)
	if !there {
		return contract.DNSRecord{}, protocol.Errorf(protocol.Unavailable, "The record was written, and the provider does not show it.")
	}
	s.Values = []string{stored}
	return recordsOf(r.Zone, s)[0], nil
}

// update puts a value in the place of another and keeps the other values of
// the name.
func (d dnsMethods) update(ctx context.Context, c *protocol.Connection, p contract.DNSRecordParams) (contract.DNSRecord, error) {
	r, none := p.Record, contract.DNSRecord{}
	name, kind, old, err := DNSRecordParts(r.ID)
	if err != nil {
		return none, err
	}
	k, err := d.writing(ctx, c, r)
	if err != nil {
		return none, err
	}
	moved := !strings.EqualFold(name, r.Name)
	if kind != r.Type && !moved {
		// Another type of the same name may forbid the new one, as a CNAME does.
		if err := drop(ctx, k, name, kind, old); err != nil {
			return none, err
		}
		return d.ensure(ctx, k, r)
	}
	if moved {
		made, err := d.ensure(ctx, k, r)
		if err == nil {
			err = drop(ctx, k, name, kind, old)
		}
		return made, err
	}
	return holding(ctx, k, r, func(s DNSSet) DNSSet {
		s = without(s, old)
		if _, there := DNSHeld(s.Values, kind, r.Value); !there {
			s.Values = append(s.Values, DNSValue(kind, r.Value))
		}
		s.TTL = d.lasting(r.TTL, s)
		return s
	})
}

func (d dnsMethods) delete(ctx context.Context, c *protocol.Connection, p contract.DNSRecordParams) (None, error) {
	name, kind, value, err := DNSRecordParts(p.Record.ID)
	if err == nil {
		err = DNSTarget(p.Record.Zone, name, kind)
	}
	if err != nil {
		return None{}, err
	}
	k, err := d.open(ctx, c, p.Record.Zone)
	if err != nil {
		return None{}, Gone(err)
	}
	return None{}, Gone(drop(ctx, k, name, kind, value))
}

func drop(ctx context.Context, k DNSKeeper, name, kind, value string) error {
	_, err := k.Change(ctx, strings.ToLower(name), kind, func(s DNSSet) DNSSet { return without(s, value) })
	return err
}

func without(s DNSSet, value string) DNSSet {
	if stored, there := DNSHeld(s.Values, s.Type, value); there {
		s.Values = slices.DeleteFunc(slices.Clone(s.Values), func(v string) bool { return v == stored })
	}
	return s
}

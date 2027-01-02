package ovh

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

//go:embed dns_guide.json
var dnsGuide []byte

const (
	defaultTTL = 300
	// zoneTTL is how long a record lasts that says nothing of it.
	zoneTTL     = 3600
	shortestTTL = 60
	dnsTries    = 10
	// together is how many records are read at once: each is a call of its own.
	together = 8
)

// domainKey is in the order the library takes it.
var domainKey = []contract.ConnectionField{
	{Key: "applicationKey", Label: "Application key", ProviderLabel: "Application Key", Hint: "The first of the three values OVHcloud shows after Create keys.",
		Required: true, Format: contract.FormatText},
	{Key: "applicationSecret", Label: "Application secret", ProviderLabel: "Application Secret", Hint: "The second value. OVHcloud shows it once.",
		Secret: true, Required: true, Format: contract.FormatText},
	{Key: "consumerKey", Label: "Consumer key", ProviderLabel: "Consumer Key", Hint: "The third value, which ties the key to your account.",
		Secret: true, Required: true, Format: contract.FormatText},
}

func dnsRules() *contract.DNSRules {
	form := contract.ConnectionForm{Kind: "api_key", Guide: module.Guide(dnsGuide), Fields: domainKey}
	return &contract.DNSRules{Name: "OVHcloud DNS", KeyRequired: true, Connection: &form}
}

func listZones(ctx context.Context, c *protocol.Connection, _ module.None) (contract.DNSZonesResult, error) {
	out := contract.DNSZonesResult{Zones: []contract.DNSZone{}}
	a, err := openAPI(c)
	if err != nil {
		return out, err
	}
	names, err := read[[]string](ctx, a, "/domain/zone")
	slices.Sort(names)
	for _, name := range names {
		name = strings.ToLower(name)
		out.Zones = append(out.Zones, contract.DNSZone{Ref: contract.Ref{ID: name}, Name: name, TTL: zoneTTL, Status: "ok"})
	}
	return out, err
}

func read[T any](ctx context.Context, a api, path string) (T, error) {
	return module.Patiently(ctx, func() (out T, err error) {
		err = a.call(ctx, http.MethodGet, path, nil, &out)
		return out, err
	})
}

func (a api) change(ctx context.Context, method, path string, in any) error {
	_, err := module.Patiently(ctx, func() (module.None, error) { return module.None{}, a.call(ctx, method, path, in, nil) })
	return err
}

// The three below are OVHcloud's domain.zone.Record, RecordCreate and
// RecordUpdate. A test holds them to the schema it publishes.
type zoneRecord struct {
	ID        int64  `json:"id"`
	FieldType string `json:"fieldType"`
	SubDomain string `json:"subDomain"`
	Target    string `json:"target"`
	TTL       int    `json:"ttl"`
}

type newRecord struct {
	FieldType string `json:"fieldType"`
	SubDomain string `json:"subDomain"`
	Target    string `json:"target"`
	TTL       int    `json:"ttl"`
}

type changedRecord struct {
	SubDomain string `json:"subDomain"`
	Target    string `json:"target"`
	TTL       int    `json:"ttl"`
}

type dnsZone struct {
	api
	zone string
}

func openDomain(_ context.Context, c *protocol.Connection, name string) (module.DNSKeeper, error) {
	a, err := openAPI(c)
	return dnsZone{a, name}, err
}

func (d dnsZone) path(format string, args ...any) string {
	return "/domain/zone/" + url.PathEscape(d.zone) + fmt.Sprintf(format, args...)
}

func (r zoneRecord) name() string {
	if r.SubDomain == "" {
		return "@"
	}
	return strings.ToLower(r.SubDomain)
}

// kind is the type of the DNS: OVHcloud has names of its own for some texts.
func (r zoneRecord) kind() string {
	switch r.FieldType {
	case "SPF", "DKIM", "DMARC":
		return "TXT"
	}
	return r.FieldType
}

func (r zoneRecord) lasts() int {
	if r.TTL == 0 {
		return zoneTTL
	}
	return r.TTL
}

// value is the record as the other providers write it. A name without its last
// dot is one inside the domain.
func (r zoneRecord) value(zone string) string {
	switch kind := r.kind(); kind {
	case "TXT":
		if text := strings.TrimSpace(r.Target); strings.HasPrefix(text, `"`) {
			return module.DNSValue(kind, strings.Join(module.DNSStrings(text), ""))
		}
		return module.DNSValue(kind, r.Target)
	case "CNAME", "NS", "MX", "SRV", "PTR":
		target := strings.TrimSpace(r.Target)
		if !strings.HasSuffix(target, ".") {
			target += "." + zone
		}
		return module.DNSWritten(kind, target)
	default:
		return module.DNSWritten(kind, r.Target)
	}
}

// held are the records of one name and type, or of all of them.
func (d dnsZone) held(ctx context.Context, name, kind string) ([]zoneRecord, error) {
	ask := url.Values{}
	if name != "" {
		ask.Set("subDomain", strings.TrimPrefix(name, "@"))
	}
	if kind != "" && kind != "TXT" {
		ask.Set("fieldType", kind)
	}
	ids, err := read[[]int64](ctx, d.api, d.path("/record?%s", ask.Encode()))
	if protocol.Is(err, protocol.NotFound) {
		return nil, protocol.Errorf(protocol.NotFound, "There is no domain %s in this OVHcloud account.", d.zone)
	}
	out := []zoneRecord{}
	for some := range slices.Chunk(ids, together) {
		all, failed := make([]zoneRecord, len(some)), make([]error, len(some))
		var reading sync.WaitGroup
		for i, id := range some {
			reading.Go(func() { all[i], failed[i] = read[zoneRecord](ctx, d.api, d.path("/record/%d", id)) })
		}
		reading.Wait()
		for i, r := range all {
			switch {
			case protocol.Is(failed[i], protocol.NotFound):
			case failed[i] != nil:
				return nil, failed[i]
			case (name == "" || r.name() == name) && (kind == "" || r.kind() == kind):
				out = append(out, r)
			}
		}
	}
	return out, err
}

func (d dnsZone) setsOf(held []zoneRecord) []module.DNSSet {
	out := []module.DNSSet{}
	for _, r := range held {
		at := slices.IndexFunc(out, func(s module.DNSSet) bool { return s.Name == r.name() && s.Type == r.kind() })
		if at < 0 {
			at = len(out)
			out = append(out, module.DNSSet{Name: r.name(), Type: r.kind(), TTL: r.lasts()})
		}
		// OVHcloud may hold the same value twice.
		if v := r.value(d.zone); !slices.Contains(out[at].Values, v) {
			out[at].Values = append(out[at].Values, v)
		}
	}
	return out
}

func (d dnsZone) Sets(ctx context.Context, name, kind string) ([]module.DNSSet, error) {
	held, err := d.held(ctx, name, kind)
	return d.setsOf(held), err
}

func (d dnsZone) Change(ctx context.Context, name, kind string, next func(module.DNSSet) module.DNSSet) (module.DNSSet, error) {
	for n := 1; ; n++ {
		held, err := d.held(ctx, name, kind)
		if err != nil {
			return module.DNSSet{}, err
		}
		now := module.DNSSet{Name: name, Type: kind}
		if sets := d.setsOf(held); len(sets) > 0 {
			now = sets[0]
		}
		after := module.WrittenDNS(next)(now)
		after.TTL = max(after.TTL, shortestTTL)
		if now.Same(after) {
			// An earlier change may have been written and never put online.
			return now, d.publish(ctx)
		}
		if err = d.put(ctx, held, now, after); err == nil {
			if err = d.publish(ctx); protocol.Is(err, protocol.PermissionDenied) {
				return now, d.undo(ctx, now, err)
			}
			return after, err
		}
		// Somebody else took away a record that was read.
		if n == dnsTries || !protocol.Is(err, protocol.NotFound) {
			return module.DNSSet{}, err
		}
		if err := sleep(ctx, time.Duration(n)*pace/20); err != nil {
			return module.DNSSet{}, err
		}
	}
}

// undo takes back what a key was allowed to write and not to put online, so
// that a refusal leaves nothing behind.
func (d dnsZone) undo(ctx context.Context, before module.DNSSet, why error) error {
	held, err := d.held(ctx, before.Name, before.Type)
	if err == nil {
		now := before
		now.TTL = 0
		err = d.put(ctx, held, now, before)
	}
	if err != nil {
		return protocol.Errorf(protocol.Unavailable, "%s was changed and could not be changed back: check it in the OVHcloud Manager. %s", before.Name, why)
	}
	return why
}

// put writes only what differs, and changes a record rather than taking it
// away and adding another.
func (d dnsZone) put(ctx context.Context, held []zoneRecord, now, after module.DNSSet) error {
	left, missing := []zoneRecord{}, slices.Clone(after.Values)
	for _, r := range held {
		v := r.value(d.zone)
		at := slices.Index(missing, v)
		if at < 0 {
			left = append(left, r)
			continue
		}
		missing = slices.Delete(missing, at, at+1)
		if now.TTL != after.TTL && r.TTL != after.TTL {
			if err := d.write(ctx, r.ID, after, v); err != nil {
				return err
			}
		}
	}
	for _, v := range missing {
		id := int64(0)
		if at := slices.IndexFunc(left, func(r zoneRecord) bool { return r.FieldType == after.Type }); at >= 0 {
			id = left[at].ID
			left = slices.Delete(left, at, at+1)
		}
		if err := d.write(ctx, id, after, v); err != nil {
			return err
		}
	}
	for _, r := range left {
		if err := module.Gone(d.change(ctx, http.MethodDelete, d.path("/record/%d", r.ID), nil)); err != nil {
			return err
		}
	}
	return nil
}

// write changes the record with that id, or adds one. OVHcloud takes a text as
// one piece, without quotes.
func (d dnsZone) write(ctx context.Context, id int64, s module.DNSSet, v string) error {
	if s.Type == "TXT" {
		if v = strings.Join(module.DNSStrings(v), ""); strings.Contains(v, `"`) {
			return protocol.Invalid("value", "Flui does not write a text with double quotes inside at OVHcloud.")
		}
	}
	name := strings.TrimPrefix(s.Name, "@")
	if id != 0 {
		return d.change(ctx, http.MethodPut, d.path("/record/%d", id), changedRecord{name, v, s.TTL})
	}
	return d.change(ctx, http.MethodPost, d.path("/record"), newRecord{s.Type, name, v, s.TTL})
}

// publish puts online what was written: until then OVHcloud only keeps it. It
// can be asked for any number of times.
func (d dnsZone) publish(ctx context.Context) error {
	var err error
	for n := range 3 {
		if n > 0 && sleep(ctx, time.Duration(n)*pace/3) != nil {
			break
		}
		if err = d.change(ctx, http.MethodPost, d.path("/refresh"), nil); err == nil {
			return nil
		}
		if protocol.Is(err, protocol.PermissionDenied) {
			return protocol.Errorf(protocol.PermissionDenied, "This key may not put the records of %s online. Create it again with the right POST /domain/zone/*/refresh.", d.zone)
		}
	}
	e := protocol.Errorf(protocol.Unavailable, "The records of %s were written, and OVHcloud did not put them online yet. Try again in a moment.", d.zone)
	var why *protocol.Error
	if errors.As(err, &why) {
		e.Provider = why.Provider
	}
	return e
}

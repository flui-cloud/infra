package vultr

import (
	"context"
	_ "embed"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

//go:embed dns_guide.json
var dnsGuide []byte

const (
	defaultTTL = 300
	// shortestTTL is what Vultr makes of anything shorter, without saying so.
	shortestTTL = 60
	// dnsTries is how often a change starts over because another writer got
	// there first.
	dnsTries = 10
)

func dns() *contract.DNSRules {
	form := contract.ConnectionForm{Kind: "token", Guide: module.Guide(dnsGuide), Fields: []contract.ConnectionField{
		{Key: "token", Label: "API key", ProviderLabel: "API Key", Hint: "Vultr console → Manage Organization → Users → flui-dns → API Access. Allow the address Flui calls from.",
			Secret: true, Required: true, Format: contract.FormatText, SavedAs: "apiKey"},
	}}
	return &contract.DNSRules{Name: "Vultr DNS", Connection: &form}
}

func listZones(ctx context.Context, c *protocol.Connection, _ module.None) (contract.DNSZonesResult, error) {
	out := contract.DNSZonesResult{Zones: []contract.DNSZone{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := every(ctx, a.Domain.List)
	for _, d := range found {
		out.Zones = append(out.Zones, contract.DNSZone{Ref: contract.Ref{ID: d.Domain}, Name: d.Domain, TTL: defaultTTL, Status: "ok"})
	}
	return out, err
}

type domain struct {
	account
	name string
}

func openDomain(ctx context.Context, c *protocol.Connection, name string) (module.DNSKeeper, error) {
	a, err := open(c)
	if err != nil {
		return nil, err
	}
	d := domain{a, strings.ToLower(name)}
	_, err = asked(ctx, func(ctx context.Context) (*govultr.Domain, *http.Response, error) { return a.Domain.Get(ctx, d.name) })
	if protocol.Is(err, protocol.NotFound) {
		return nil, protocol.Errorf(protocol.NotFound, "There is no domain %s in this Vultr account.", name)
	}
	return d, err
}

// held are the records of one name and type, or of all of them. Vultr keeps
// one for each value.
func (d domain) held(ctx context.Context, name, kind string) ([]govultr.DomainRecord, error) {
	all, err := every(ctx, func(ctx context.Context, o *govultr.ListOptions) ([]govultr.DomainRecord, *govultr.Meta, *http.Response, error) {
		return d.DomainRecord.List(ctx, d.name, o)
	})
	return slices.DeleteFunc(all, func(r govultr.DomainRecord) bool {
		return name != "" && shown(r.Name) != name || kind != "" && r.Type != kind
	}), err
}

func (d domain) Sets(ctx context.Context, name, kind string) ([]module.DNSSet, error) {
	all, err := d.held(ctx, name, kind)
	out := []module.DNSSet{}
	for _, r := range all {
		at := slices.IndexFunc(out, func(s module.DNSSet) bool { return s.Name == shown(r.Name) && s.Type == r.Type })
		if at < 0 {
			at = len(out)
			out = append(out, module.DNSSet{Name: shown(r.Name), Type: r.Type, TTL: r.TTL})
		}
		out[at].Values = append(out[at].Values, value(r))
	}
	return out, err
}

func (d domain) Change(ctx context.Context, name, kind string, next func(module.DNSSet) module.DNSSet) (module.DNSSet, error) {
	for n := 1; ; n++ {
		held, err := d.held(ctx, name, kind)
		if err != nil {
			return module.DNSSet{}, err
		}
		now := module.DNSSet{Name: name, Type: kind}
		for _, r := range held {
			now.Values, now.TTL = append(now.Values, value(r)), held[0].TTL
		}
		after := module.WrittenDNS(next)(now)
		after.TTL = max(after.TTL, shortestTTL)
		if now.Same(after) {
			return now, nil
		}
		if err = d.put(ctx, held, after); err == nil {
			return after, nil
		}
		if n == dnsTries || !overtaken(err) {
			return module.DNSSet{}, err
		}
		if err := pause(ctx, time.Duration(n)*pace/20); err != nil {
			return module.DNSSet{}, err
		}
	}
}

// overtaken says that the records are no longer the ones that were read.
func overtaken(err error) bool {
	return protocol.Is(err, protocol.NotFound) || protocol.Is(err, protocol.InvalidRequest) && aboutWriters.MatchString(err.Error())
}

var aboutWriters = regexp.MustCompile(`(?i)duplicate record|must match the TTL`)

// put writes only what differs, one value at a time, and changes a record
// rather than taking it away and adding another.
func (d domain) put(ctx context.Context, held []govultr.DomainRecord, after module.DNSSet) error {
	keep, left, missing := []govultr.DomainRecord{}, []govultr.DomainRecord{}, slices.Clone(after.Values)
	for _, r := range held {
		if at := slices.Index(missing, value(r)); at >= 0 {
			keep, missing = append(keep, r), slices.Delete(missing, at, at+1)
		} else {
			left = append(left, r)
		}
	}
	if len(held) > 1 && len(after.Values) > 0 && held[0].TTL != after.TTL {
		return d.retime(ctx, append(keep, left...), after)
	}
	if len(keep) > 0 && keep[0].TTL != after.TTL {
		if err := d.write(ctx, keep[0].ID, after, value(keep[0])); err != nil {
			return err
		}
	}
	for _, v := range missing {
		id := ""
		if len(left) > 0 {
			id, left = left[0].ID, left[1:]
		}
		if err := d.write(ctx, id, after, v); err != nil {
			return err
		}
	}
	return d.removeAll(ctx, left)
}

// retime changes how long several values last. Vultr refuses another time
// while the name holds other values, so all but the first leave and come back.
func (d domain) retime(ctx context.Context, held []govultr.DomainRecord, after module.DNSSet) error {
	values := slices.Clone(after.Values)
	if at := slices.Index(values, value(held[0])); at > 0 {
		values[0], values[at] = values[at], values[0]
	}
	err := d.removeAll(ctx, held[1:])
	for n, v := range values {
		if err != nil {
			break
		}
		id := ""
		if n == 0 {
			id = held[0].ID
		}
		err = d.write(ctx, id, after, v)
	}
	if err == nil || d.restore(ctx, held, after) == nil {
		return err
	}
	// Starting over would read what is left as all there was.
	return protocol.Errorf(protocol.Unavailable, "Vultr stopped while the values of %s were being written again. It should hold: %s. %s", after.Name, strings.Join(after.Values, ", "), err)
}

// restore puts back the values that left, beside the ones there are now, also
// when the time of the request is over.
func (d domain) restore(ctx context.Context, held []govultr.DomainRecord, s module.DNSSet) error {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer stop()
	now, err := d.held(ctx, s.Name, s.Type)
	if err != nil {
		return err
	}
	if s.TTL = held[0].TTL; len(now) > 0 {
		s.TTL = now[0].TTL
	}
	for _, r := range held {
		if slices.ContainsFunc(now, func(o govultr.DomainRecord) bool { return value(o) == value(r) }) {
			continue
		}
		if err := d.write(ctx, "", s, value(r)); err != nil {
			return err
		}
	}
	return nil
}

// write changes the record with that id, or adds one.
func (d domain) write(ctx context.Context, id string, s module.DNSSet, v string) error {
	name, data, priority := s.Name, v, (*int)(nil)
	if name == "@" {
		name = ""
	}
	switch s.Type {
	case "TXT":
		if data = joined(v); strings.Contains(data, `"`) {
			return protocol.Invalid("value", "Vultr does not keep a TXT value with double quotes inside.")
		}
	case "MX", "SRV":
		first, rest, _ := strings.Cut(strings.TrimSpace(v), " ")
		n, err := strconv.Atoi(first)
		if err != nil || rest == "" {
			return protocol.Invalid("value", "A value of type %s starts with its priority, as in \"10 mail.example.com\".", s.Type)
		}
		priority, data = &n, strings.TrimSuffix(strings.TrimSpace(rest), ".")
	case "CNAME", "NS":
		data = strings.TrimSuffix(v, ".")
	}
	return soon(ctx, func() error {
		if id != "" {
			return told(ctx, func(ctx context.Context) error {
				return d.DomainRecord.Update(ctx, d.name, id, &govultr.DomainRecordUpdateReq{Data: data, TTL: s.TTL, Priority: priority})
			})
		}
		_, err := asked(ctx, func(ctx context.Context) (*govultr.DomainRecord, *http.Response, error) {
			return d.DomainRecord.Create(ctx, d.name, &govultr.DomainRecordCreateReq{Name: name, Type: s.Type, Data: data, TTL: s.TTL, Priority: priority})
		})
		return err
	})
}

// soon makes a change again when Vultr says it came too soon.
func soon(ctx context.Context, do func() error) error {
	_, err := module.Patiently(ctx, func() (module.None, error) { return module.None{}, do() })
	return err
}

func (d domain) removeAll(ctx context.Context, all []govultr.DomainRecord) error {
	for _, r := range all {
		err := soon(ctx, func() error {
			return told(ctx, func(ctx context.Context) error { return d.DomainRecord.Delete(ctx, d.name, r.ID) })
		})
		if err = module.Gone(err); err != nil {
			return err
		}
	}
	return nil
}

func shown(name string) string {
	if name == "" {
		return "@"
	}
	return name
}

var cutTXT = regexp.MustCompile(`"\s+"`)

// joined is a TXT value without the quotes of its parts, which Vultr cuts
// itself when it answers.
func joined(v string) string {
	return cutTXT.ReplaceAllString(strings.TrimSuffix(strings.TrimPrefix(v, `"`), `"`), "")
}

// value is a record as the other providers write it: with the priority before
// it and the last dot of a name.
func value(r govultr.DomainRecord) string {
	switch r.Type {
	case "TXT":
		return module.DNSValue("TXT", joined(r.Data))
	case "MX", "SRV":
		return module.DNSWritten(r.Type, strconv.Itoa(r.Priority)+" "+r.Data)
	}
	return module.DNSWritten(r.Type, r.Data)
}

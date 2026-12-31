package hetzner

import (
	"context"
	"errors"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

const (
	defaultTTL = 300
	// tries is how often a write starts over because another writer got there
	// first; the time of the request ends it sooner.
	tries = 20
	pause = 50 * time.Millisecond
)

// rrset is one name and type of one domain.
type rrset struct {
	h    *hcloud.Client
	zone string
	name string
	kind hcloud.ZoneRRSetType
}

var (
	// The library puts name and type into the path as they are.
	pathName = regexp.MustCompile(`^[^/?#%:\s]+$`)
	pathType = regexp.MustCompile(`^[A-Z]+$`)
)

func target(c *protocol.Connection, zone, name, kind string) (rrset, error) {
	h, err := open(c)
	switch {
	case err != nil:
		return rrset{}, err
	case zone == "":
		return rrset{}, protocol.Invalid("zone", "Say which domain to write to.")
	case !pathName.MatchString(name) || name == "." || name == "..":
		return rrset{}, protocol.Invalid("name", "This is not the name of a record. The domain itself is written @.")
	case !pathType.MatchString(kind):
		return rrset{}, protocol.Invalid("type", "This is not a type of record.")
	}
	return rrset{h, zone, name, hcloud.ZoneRRSetType(kind)}, nil
}

func (t rrset) domain() *hcloud.Zone { return &hcloud.Zone{Name: url.PathEscape(t.zone)} }

func (t rrset) handle() *hcloud.ZoneRRSet {
	return &hcloud.ZoneRRSet{Zone: t.domain(), Name: t.name, Type: t.kind}
}

// read answers nil for a name that holds nothing, and for a missing domain.
func (t rrset) read(ctx context.Context) (*hcloud.ZoneRRSet, error) {
	set, _, err := t.h.Zone.GetRRSetByNameAndType(ctx, t.domain(), t.name, t.kind)
	if err != nil {
		return nil, refusal(ctx, err)
	}
	return set, nil
}

// change reads the set and writes what follows from it. It starts over only
// when Hetzner refused and another writer is the reason; a call nobody
// answered is never sent again.
func (t rrset) change(ctx context.Context, write func(*hcloud.ZoneRRSet) error) error {
	for n := 1; ; n++ {
		set, err := t.read(ctx)
		if err != nil {
			return err
		}
		refused := write(set)
		var e *protocol.Error
		if !errors.As(refused, &e) || n == tries ||
			e.Code != protocol.Conflict && e.Code != protocol.InvalidRequest && e.Code != protocol.NotFound {
			return refused
		}
		// A set somebody else is creating may be refused before it can be read.
		if e.Code != protocol.Conflict || !e.Retryable && !taken(e) {
			if now, err := t.read(ctx); err != nil || unmoved(set, now) {
				return refused
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(min(n, 10)) * pause):
		}
	}
}

func taken(e *protocol.Error) bool {
	return e.Provider != nil && e.Provider.Code == string(hcloud.ErrorCodeUniquenessError)
}

func unmoved(a, b *hcloud.ZoneRRSet) bool {
	if a == nil || b == nil {
		return a == b
	}
	return slices.Equal(stored(a), stored(b)) && seconds(a) == seconds(b) && maps.Equal(a.Labels, b.Labels)
}

// stored lists the values of a set in one order.
func stored(set *hcloud.ZoneRRSet) []string {
	out := []string{}
	for _, r := range set.Records {
		out = append(out, r.Value)
	}
	slices.Sort(out)
	return out
}

// done waits until Hetzner has made the change it accepted.
func (t rrset) done(ctx context.Context, action *hcloud.Action, err error) error {
	if err == nil {
		err = t.h.Action.WaitFor(ctx, action)
	}
	var failed hcloud.ActionError
	switch {
	case err == nil:
		return nil
	case ctx.Err() == nil && errors.As(err, &failed):
		return protocol.Errorf(protocol.Unavailable, "Hetzner could not make the change.").From(failed.Code, failed.Message)
	}
	return refusal(ctx, err)
}

func (t rrset) create(ctx context.Context, values []string, ttl int, labels contract.Labels) error {
	if ttl <= 0 {
		ttl = defaultTTL
	}
	records := []hcloud.ZoneRRSetRecord{}
	for _, v := range values {
		records = append(records, hcloud.ZoneRRSetRecord{Value: v})
	}
	made, _, err := t.h.Zone.CreateRRSet(ctx, t.domain(), hcloud.ZoneRRSetCreateOpts{Name: t.name, Type: t.kind, TTL: &ttl, Labels: labels, Records: records})
	err = t.done(ctx, made.Action, err)
	if protocol.Is(err, protocol.NotFound) {
		return protocol.Errorf(protocol.NotFound, "Hetzner has no domain %s in this project.", t.zone)
	}
	return err
}

func (t rrset) overwrite(ctx context.Context, values ...string) error {
	records := []hcloud.ZoneRRSetRecord{}
	for _, v := range values {
		records = append(records, hcloud.ZoneRRSetRecord{Value: v})
	}
	action, _, err := t.h.Zone.SetRRSetRecords(ctx, t.handle(), hcloud.ZoneRRSetSetRecordsOpts{Records: records})
	return t.done(ctx, action, err)
}

// drop removes one value; Hetzner removes the set with its last one.
func (t rrset) drop(ctx context.Context, stored string) error {
	action, _, err := t.h.Zone.RemoveRRSetRecords(ctx, t.handle(), hcloud.ZoneRRSetRemoveRecordsOpts{
		Records: []hcloud.ZoneRRSetRecord{{Value: stored}}})
	return t.done(ctx, action, err)
}

func (t rrset) retime(ctx context.Context, set *hcloud.ZoneRRSet, ttl int) error {
	if ttl <= 0 || ttl == seconds(set) {
		return nil
	}
	action, _, err := t.h.Zone.ChangeRRSetTTL(ctx, t.handle(), hcloud.ZoneRRSetChangeTTLOpts{TTL: &ttl})
	return t.done(ctx, action, err)
}

// label replaces the labels of the whole set, when the caller gave some.
func (t rrset) label(ctx context.Context, set *hcloud.ZoneRRSet, labels contract.Labels) error {
	if len(labels) == 0 || maps.Equal(set.Labels, labels) {
		return nil
	}
	if _, _, err := t.h.Zone.UpdateRRSet(ctx, t.handle(), hcloud.ZoneRRSetUpdateOpts{Labels: labels}); err != nil {
		return refusal(ctx, err)
	}
	return nil
}

func seconds(set *hcloud.ZoneRRSet) int {
	if set.TTL == nil {
		return 0
	}
	return *set.TTL
}

// held finds a value as the set stores it. A TXT value may be given bare.
func held(set *hcloud.ZoneRRSet, value string) (string, bool) {
	for _, want := range []string{value, quoted(string(set.Type), value)} {
		if slices.ContainsFunc(set.Records, func(r hcloud.ZoneRRSetRecord) bool { return r.Value == want }) {
			return want, true
		}
	}
	return "", false
}

var strung = regexp.MustCompile(`^"(\\.|[^"\\])*"(\s+"(\\.|[^"\\])*")*$`)

// quoted writes a TXT value as Hetzner takes it: strings in double quotes, each
// of at most 255 bytes. Other types are left as they are.
func quoted(kind, value string) string {
	if kind != string(hcloud.ZoneRRSetTypeTXT) {
		return value
	}
	rest := strings.TrimSpace(value)
	if strung.MatchString(rest) {
		return rest
	}
	chunks := []string{}
	for {
		n := min(len(rest), 255)
		for n < len(rest) && n > 0 && !utf8.RuneStart(rest[n]) {
			n--
		}
		chunks = append(chunks, `"`+strings.ReplaceAll(rest[:n], `"`, `\"`)+`"`)
		if rest = rest[n:]; rest == "" {
			return strings.Join(chunks, " ")
		}
	}
}

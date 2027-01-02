package oracle

import (
	"cmp"
	"context"
	_ "embed"
	"slices"
	"strings"

	sdk "github.com/oracle/oci-go-sdk/v65/dns"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

//go:embed dns_guide.json
var dnsGuide []byte

const (
	defaultTTL = 300
	dnsVersion = "20180115"
	noDomains  = "This user of Oracle Cloud may not work on domains. Its group needs a policy that lets it read dns-zones and use dns-records."
)

func dnsRules(account []contract.ConnectionField) *contract.DNSRules {
	form := contract.ConnectionForm{Kind: "api_key", Guide: module.Guide(dnsGuide), Fields: slices.Clone(account)}
	for i, f := range form.Fields {
		switch f.Key {
		case "configuration":
			form.Fields[i].Hint = "Oracle Cloud console → Domains → Default → User management → flui-dns → API keys → Add API key. Paste the text shown after Add."
		case "compartment":
			form.Fields[i].Hint = "Only when the domains are in a compartment and not in the root of the account"
		}
	}
	return &contract.DNSRules{Name: "Oracle Cloud DNS", Connection: &form, SettlesIn: 120}
}

// aboutDomains says what is missing to somebody who works on domains. Oracle answers
// "not found" to who may not look.
func aboutDomains(err error) error {
	err = said(err)
	if protocol.Is(err, protocol.PermissionDenied) || code(err) == hiddenOrGone {
		return protocol.Errorf(protocol.PermissionDenied, noDomains).From(hiddenOrGone, "")
	}
	return err
}

// slowly reads one page. The DNS of Oracle refuses the calls of a busy moment.
func slowly[T any](ctx context.Context, read func() (T, error)) (T, error) {
	return module.Patiently(ctx, func() (T, error) {
		out, err := read()
		return out, said(err)
	})
}

// domain is one public domain of this account.
type domain struct {
	region
	name string
}

// zones are the public ones that are written here, all of them or the one of
// this name.
func (r region) zones(ctx context.Context, name string) ([]sdk.ZoneSummary, error) {
	in := sdk.ListZonesRequest{CompartmentId: &r.compartment, Scope: sdk.ListZonesScopeGlobal, Limit: new(int64(100))}
	if name != "" {
		in.Name = &name
	}
	all, err := listed(func(z sdk.ZoneSummary) bool {
		return z.ZoneType != sdk.ZoneSummaryZoneTypePrimary || z.Scope == sdk.ScopePrivate ||
			z.LifecycleState == sdk.ZoneSummaryLifecycleStateDeleted || z.LifecycleState == sdk.ZoneSummaryLifecycleStateDeleting
	}, func(page *string) ([]sdk.ZoneSummary, *string, error) {
		in.Page = page
		out, err := slowly(ctx, func() (sdk.ListZonesResponse, error) { return r.domains.ListZones(ctx, in) })
		return out.Items, out.OpcNextPage, err
	})
	return all, aboutDomains(err)
}

func listZones(ctx context.Context, c *protocol.Connection, _ module.None) (contract.DNSZonesResult, error) {
	out := contract.DNSZonesResult{Zones: []contract.DNSZone{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	r, err := a.in(a.home)
	if err != nil {
		return out, err
	}
	found, err := r.zones(ctx, "")
	for _, z := range found {
		out.Zones = append(out.Zones, contract.DNSZone{Ref: contract.Ref{ID: value(z.Id)}, Name: strings.ToLower(value(z.Name)), TTL: defaultTTL, Status: "ok"})
	}
	return out, err
}

// openDomain asks nothing: Oracle takes the name of a domain for its id, and
// lets a user list domains once a second only.
func openDomain(_ context.Context, c *protocol.Connection, name string) (module.DNSKeeper, error) {
	a, err := open(c)
	if err != nil {
		return nil, err
	}
	r, err := a.in(a.home)
	return domain{r, name}, err
}

// because tells a domain that is not there from one that may not be touched,
// for which Oracle has the same answer.
func (d domain) because(ctx context.Context, err error) error {
	err = said(err)
	if code(err) != hiddenOrGone {
		return aboutDomains(err)
	}
	found, wrong := d.zones(ctx, d.name)
	if wrong == nil && len(found) == 0 {
		return protocol.Errorf(protocol.NotFound, "Oracle Cloud has no public domain %s in this compartment.", d.name)
	}
	return cmp.Or(wrong, aboutDomains(err))
}

func (d domain) full(name string) string {
	if name == "@" {
		return d.name
	}
	return name + "." + d.name
}

func (d domain) short(full string) string {
	if full = strings.ToLower(full); full == d.name {
		return "@"
	}
	return strings.TrimSuffix(full, "."+d.name)
}

// held are the records, one for each value. What Oracle calls their version is
// the same for all the values of one name and type, which fit in one page.
func (d domain) held(ctx context.Context, name, kind string) ([]sdk.Record, error) {
	in := sdk.GetZoneRecordsRequest{ZoneNameOrId: &d.name, CompartmentId: &d.compartment, Scope: sdk.GetZoneRecordsScopeGlobal, Limit: new(int64(100))}
	if name != "" {
		in.Domain = new(d.full(name))
	}
	if kind != "" {
		in.Rtype = &kind
	}
	all, err := listed(func(r sdk.Record) bool { return value(r.Rtype) == "SOA" }, func(page *string) ([]sdk.Record, *string, error) {
		in.Page = page
		out, err := slowly(ctx, func() (sdk.GetZoneRecordsResponse, error) { return d.domains.GetZoneRecords(ctx, in) })
		return out.Items, out.OpcNextPage, err
	})
	return all, d.because(ctx, err)
}

func (d domain) Sets(ctx context.Context, name, kind string) ([]module.DNSSet, error) {
	all, err := d.held(ctx, name, kind)
	out := []module.DNSSet{}
	for _, r := range all {
		s := module.DNSSet{Name: d.short(value(r.Domain)), Type: value(r.Rtype), TTL: value(r.Ttl)}
		at := slices.IndexFunc(out, func(o module.DNSSet) bool { return o.Name == s.Name && o.Type == s.Type })
		if at < 0 {
			at = len(out)
			out = append(out, s)
		}
		out[at].Values = append(out[at].Values, value(r.Rdata))
	}
	return out, err
}

// Change puts one set in the place of another, both or nothing, as long as the
// one there still has the version that was read.
func (d domain) Change(ctx context.Context, name, kind string, next func(module.DNSSet) module.DNSSet) (module.DNSSet, error) {
	version, full := (*string)(nil), d.full(name)
	read := func() (module.DNSSet, error) {
		now := module.DNSSet{Name: name, Type: kind}
		all, err := d.held(ctx, name, kind)
		version = nil
		for n, r := range all {
			if n == 0 {
				version = r.RrsetVersion
			}
			now.TTL = value(r.Ttl)
			now.Values = append(now.Values, value(r.Rdata))
		}
		return now, err
	}
	return module.SwapDNS(ctx, pace/20, module.WrittenDNS(next), read, func(after module.DNSSet) (bool, error) {
		asks := []sdk.RecordOperation{{Operation: sdk.RecordOperationOperationProhibit, Domain: &full, Rtype: &kind}}
		if version != nil {
			asks = []sdk.RecordOperation{{Operation: sdk.RecordOperationOperationRequire, Domain: &full, Rtype: &kind, RrsetVersion: version},
				{Operation: sdk.RecordOperationOperationRemove, Domain: &full, Rtype: &kind}}
		}
		for _, v := range after.Values {
			asks = append(asks, sdk.RecordOperation{Operation: sdk.RecordOperationOperationAdd, Domain: &full, Rtype: &kind, Rdata: &v, Ttl: &after.TTL})
		}
		_, err := d.domains.PatchRRSet(ctx, sdk.PatchRRSetRequest{ZoneNameOrId: &d.name, CompartmentId: &d.compartment, Scope: sdk.PatchRRSetScopeGlobal,
			Domain: &full, Rtype: &kind, PatchRrSetDetails: sdk.PatchRrSetDetails{Items: asks}})
		err = d.because(ctx, err)
		// It says so when the version is another one, when somebody else is
		// writing in the same moment, and of a domain that is still being made.
		return code(err) == wrongState, err
	})
}

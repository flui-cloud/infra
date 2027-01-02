package google

import (
	"context"
	_ "embed"
	"strings"

	"google.golang.org/api/dns/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

//go:embed dns_guide.json
var dnsGuide []byte

const defaultTTL = 300

func dnsRules(account []contract.ConnectionField) *contract.DNSRules {
	form := contract.ConnectionForm{Kind: "service_account", Guide: module.Guide(dnsGuide), Fields: account}
	return &contract.DNSRules{Name: "Google Cloud DNS", Connection: &form, SettlesIn: 60}
}

// slowly follows a list to its end, and waits when Google asks to slow down.
func slowly(ctx context.Context, page func(next string) (string, error)) error {
	for next := ""; ; {
		var err error
		if next, err = module.Patiently(ctx, func() (string, error) { return page(next) }); err != nil || next == "" {
			return err
		}
	}
}

// zones are the public ones, all of them or the ones of this name.
func (a account) zones(ctx context.Context, name string) ([]*dns.ManagedZone, error) {
	call, out := a.dns.ManagedZones.List(a.project).Context(ctx), []*dns.ManagedZone{}
	if name != "" {
		call = call.DnsName(name + ".")
	}
	err := slowly(ctx, func(next string) (string, error) {
		p, err := call.PageToken(next).Do()
		if err != nil {
			return "", said(err)
		}
		for _, z := range p.ManagedZones {
			if z.Visibility != "private" {
				out = append(out, z)
			}
		}
		return p.NextPageToken, nil
	})
	return sorted(out, err, func(z *dns.ManagedZone) string { return z.DnsName + z.Name })
}

func listZones(ctx context.Context, c *protocol.Connection, _ module.None) (contract.DNSZonesResult, error) {
	out := contract.DNSZonesResult{Zones: []contract.DNSZone{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := a.zones(ctx, "")
	for _, z := range found {
		out.Zones = append(out.Zones, contract.DNSZone{Ref: contract.Ref{ID: z.Name}, Name: strings.TrimSuffix(z.DnsName, "."), TTL: defaultTTL, Status: "ok"})
	}
	return out, err
}

// domain is one public domain of this project.
type domain struct {
	account
	id, name string
}

func openDomain(ctx context.Context, c *protocol.Connection, name string) (module.DNSKeeper, error) {
	a, err := open(c)
	if err != nil {
		return nil, err
	}
	found, err := a.zones(ctx, name)
	switch {
	case err != nil:
		return nil, err
	case len(found) == 0:
		return nil, protocol.Errorf(protocol.NotFound, "Google Cloud DNS has no public domain %s in this project.", name)
	case len(found) > 1:
		return nil, protocol.Errorf(protocol.Conflict, "Google Cloud DNS holds the domain %s more than once. Delete the zone that is not in use.", name)
	}
	return domain{a, found[0].Name, name}, nil
}

func (d domain) full(name string) string {
	if name == "@" {
		return d.name + "."
	}
	return name + "." + d.name + "."
}

func (d domain) shown(s *dns.ResourceRecordSet) module.DNSSet {
	name := "@"
	if s.Name != d.full("@") {
		name = strings.TrimSuffix(s.Name, "."+d.full("@"))
	}
	return module.DNSSet{Name: name, Type: s.Type, Values: s.Rrdatas, TTL: int(s.Ttl)}
}

func (d domain) held(ctx context.Context, name, kind string) ([]*dns.ResourceRecordSet, error) {
	call, out := d.dns.ResourceRecordSets.List(d.project, d.id).Context(ctx), []*dns.ResourceRecordSet{}
	if name != "" {
		call = call.Name(d.full(name))
		if kind != "" {
			call = call.Type(kind)
		}
	}
	err := slowly(ctx, func(next string) (string, error) {
		p, err := call.PageToken(next).Do()
		if err != nil {
			return "", said(err)
		}
		for _, s := range p.Rrsets {
			if kind == "" || s.Type == kind {
				out = append(out, s)
			}
		}
		return p.NextPageToken, nil
	})
	return out, err
}

func (d domain) Sets(ctx context.Context, name, kind string) ([]module.DNSSet, error) {
	found, err := d.held(ctx, name, kind)
	out := []module.DNSSet{}
	for _, s := range found {
		out = append(out, d.shown(s))
	}
	return out, err
}

// Change puts one set in the place of another, both or nothing: Google refuses
// when the old one is not exactly as it was read.
func (d domain) Change(ctx context.Context, name, kind string, next func(module.DNSSet) module.DNSSet) (module.DNSSet, error) {
	var held *dns.ResourceRecordSet
	read := func() (module.DNSSet, error) {
		held = nil
		found, err := d.held(ctx, name, kind)
		if err != nil || len(found) == 0 {
			return module.DNSSet{Name: name, Type: kind}, err
		}
		held = found[0]
		return d.shown(held), nil
	}
	return module.SwapDNS(ctx, pace/20, module.WrittenDNS(next), read, func(after module.DNSSet) (bool, error) {
		change := &dns.Change{}
		if held != nil {
			if held.RoutingPolicy != nil {
				return false, protocol.Errorf(protocol.Conflict, "Google Cloud DNS answers %s with a routing policy, which Flui leaves alone. Remove it in the Google Cloud console first.", strings.TrimSuffix(held.Name, "."))
			}
			change.Deletions = []*dns.ResourceRecordSet{held}
		}
		if len(after.Values) > 0 {
			change.Additions = []*dns.ResourceRecordSet{{Name: d.full(name), Type: kind, Ttl: int64(after.TTL), Rrdatas: after.Values}}
		}
		_, err := d.dns.Changes.Create(d.project, d.id, change).Context(ctx).Do()
		err = said(err)
		why := code(err)
		return why == alreadyThere || why == "conditionnotmet", err
	})
}

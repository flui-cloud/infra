package azure

import (
	"context"
	_ "embed"
	"errors"
	"slices"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/dns/armdns"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

//go:embed dns_guide.json
var dnsGuide []byte

const defaultTTL = 300

func dnsRules(account []contract.ConnectionField) *contract.DNSRules {
	form := contract.ConnectionForm{Kind: "service_account", Guide: module.Guide(dnsGuide), Fields: slices.Clone(account)}
	for i, f := range form.Fields {
		switch f.Key {
		case "subscription":
			form.Fields[i].Hint = "Azure portal → Subscriptions. The one that holds the domains, where the application has the role DNS Zone Contributor."
		case "resourceGroup":
			form.Fields[i].Hint = "Only when the application has its role in one resource group and not in the whole subscription."
		}
	}
	return &contract.DNSRules{Name: "Azure DNS", Connection: &form, SettlesIn: 120}
}

// aboutDomains says what is missing to somebody who works on domains.
func aboutDomains(err error) error {
	err = said(err)
	var e *protocol.Error
	if errors.As(err, &e) && e.Code == protocol.PermissionDenied && e.Message == noRight {
		e.Message = "This application may not change domains in Azure. Give it the role DNS Zone Contributor in the subscription, or in the resource group of the domains."
	}
	return err
}

// slowly reads a whole list, and starts over when Azure asks to slow down: its
// library goes no further after a page that was refused.
func slowly[R, T any](ctx context.Context, pages func() *runtime.Pager[R], items func(R) []*T) ([]*T, error) {
	return module.Patiently(ctx, func() ([]*T, error) { return listed(ctx, pages(), items) })
}

type zone struct{ group, name string }

// zones are the public ones the application sees. One with a role in a single
// resource group may not ask for the whole subscription.
func (a account) zones(ctx context.Context) ([]zone, error) {
	all, err := slowly(ctx, func() *runtime.Pager[armdns.ZonesClientListResponse] { return a.domains.NewListPager(nil) }, func(p armdns.ZonesClientListResponse) []*armdns.Zone { return p.Value })
	if protocol.Is(err, protocol.PermissionDenied) {
		some, narrower := slowly(ctx, func() *runtime.Pager[armdns.ZonesClientListByResourceGroupResponse] {
			return a.domains.NewListByResourceGroupPager(a.group, nil)
		}, func(p armdns.ZonesClientListByResourceGroupResponse) []*armdns.Zone { return p.Value })
		if narrower == nil && len(some) > 0 {
			all, err = some, nil
		}
	}
	out := []zone{}
	for _, z := range all {
		id, wrong := arm.ParseResourceID(value(z.ID))
		if wrong != nil || value(orNew(z.Properties).ZoneType) == armdns.ZoneTypePrivate {
			continue
		}
		out = append(out, zone{id.ResourceGroupName, strings.ToLower(value(z.Name))})
	}
	slices.SortFunc(out, func(x, y zone) int { return strings.Compare(x.name+"/"+x.group, y.name+"/"+y.group) })
	return out, aboutDomains(err)
}

func listZones(ctx context.Context, c *protocol.Connection, _ module.None) (contract.DNSZonesResult, error) {
	out := contract.DNSZonesResult{Zones: []contract.DNSZone{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := a.zones(ctx)
	for _, z := range found {
		out.Zones = append(out.Zones, contract.DNSZone{Ref: contract.Ref{ID: z.group + "/" + z.name}, Name: z.name, TTL: defaultTTL, Status: "ok"})
	}
	return out, err
}

// domain is one public domain of this subscription.
type domain struct {
	account
	zone
}

func openDomain(ctx context.Context, c *protocol.Connection, name string) (module.DNSKeeper, error) {
	a, err := open(c)
	if err != nil {
		return nil, err
	}
	found, err := a.zones(ctx)
	if err != nil {
		return nil, err
	}
	found = slices.DeleteFunc(found, func(z zone) bool { return z.name != name })
	switch len(found) {
	case 0:
		return nil, protocol.Errorf(protocol.NotFound, "Azure DNS has no public domain %s in this subscription.", name)
	case 1:
		return domain{a, found[0]}, nil
	}
	return nil, protocol.Errorf(protocol.Conflict, "Azure DNS holds the domain %s more than once. Delete the DNS zone that is not in use.", name)
}

func shownSet(s *armdns.RecordSet) module.DNSSet {
	kind, p := value(s.Type), orNew(s.Properties)
	kind = kind[strings.LastIndexByte(kind, '/')+1:]
	return module.DNSSet{Name: strings.ToLower(value(s.Name)), Type: kind, Values: valuesOf(kind, p), TTL: int(value(p.TTL))}
}

func (d domain) Sets(ctx context.Context, name, kind string) ([]module.DNSSet, error) {
	all, err := slowly(ctx, func() *runtime.Pager[armdns.RecordSetsClientListByDNSZoneResponse] {
		return d.records.NewListByDNSZonePager(d.zone.group, d.zone.name, nil)
	}, func(p armdns.RecordSetsClientListByDNSZoneResponse) []*armdns.RecordSet { return p.Value })
	out := []module.DNSSet{}
	for _, r := range all {
		if s := shownSet(r); (name == "" || s.Name == name) && (kind == "" || s.Type == kind) && len(s.Values) > 0 {
			out = append(out, s)
		}
	}
	return out, aboutDomains(err)
}

// Change says which version of the set it takes the place of: Azure refuses
// when somebody else wrote another one.
func (d domain) Change(ctx context.Context, name, kind string, next func(module.DNSSet) module.DNSSet) (module.DNSSet, error) {
	var held *armdns.RecordSet
	read := func() (module.DNSSet, error) {
		held = nil
		got, err := module.Patiently(ctx, func() (armdns.RecordSetsClientGetResponse, error) {
			got, err := d.records.Get(ctx, d.zone.group, d.zone.name, name, armdns.RecordType(kind), nil)
			return got, aboutDomains(err)
		})
		if err = module.Gone(err); err != nil || value(got.Name) == "" {
			return module.DNSSet{Name: name, Type: kind}, err
		}
		held = &got.RecordSet
		s := shownSet(held)
		s.Type = kind
		return s, nil
	}
	return module.SwapDNS(ctx, pace/20, module.WrittenDNS(next), read, func(after module.DNSSet) (bool, error) {
		if held != nil && value(orNew(orNew(held.Properties).TargetResource).ID) != "" {
			return false, protocol.Errorf(protocol.Conflict, "Azure DNS answers %s with an alias to one of its resources, which Flui leaves alone. Remove it in the Azure portal first.", name)
		}
		err := d.put(ctx, held, after)
		return code(err) == "PreconditionFailed", err
	})
}

func (d domain) put(ctx context.Context, held *armdns.RecordSet, after module.DNSSet) error {
	kind := armdns.RecordType(after.Type)
	if len(after.Values) == 0 {
		_, err := d.records.Delete(ctx, d.zone.group, d.zone.name, after.Name, kind, &armdns.RecordSetsClientDeleteOptions{IfMatch: held.Etag})
		return module.Gone(aboutDomains(err))
	}
	p, err := recordsOf(after.Type, after.Values)
	if err != nil {
		return err
	}
	p.TTL = new(int64(after.TTL))
	which := &armdns.RecordSetsClientCreateOrUpdateOptions{IfNoneMatch: new("*")}
	if held != nil {
		p.Metadata = orNew(held.Properties).Metadata
		which = &armdns.RecordSetsClientCreateOrUpdateOptions{IfMatch: held.Etag}
	}
	_, err = d.records.CreateOrUpdate(ctx, d.zone.group, d.zone.name, after.Name, kind, armdns.RecordSet{Properties: p}, which)
	return aboutDomains(err)
}

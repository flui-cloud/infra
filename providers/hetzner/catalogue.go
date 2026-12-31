package hetzner

import (
	"context"
	"slices"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

const currency = "EUR"

func money(net, gross string) *contract.Money {
	if net == "" {
		return nil
	}
	return &contract.Money{Net: net, Gross: gross, Currency: currency}
}

func leaving(d *hcloud.DeprecationInfo) *contract.Deprecation {
	if d == nil {
		return nil
	}
	return &contract.Deprecation{AnnouncedAt: moment(d.Announced), UnavailableAt: moment(d.UnavailableAfter)}
}

// machine is named the way servers name it: that is what Flui saves.
func machine(t *hcloud.ServerType, only string, now time.Time) contract.Machine {
	m := contract.Machine{ID: t.Name, Name: t.Name, Description: t.Description, VCPU: t.Cores, MemoryGb: float64(t.Memory),
		Disk: contract.Disk{Gb: t.Disk, Kind: string(t.StorageType)}, CPU: string(t.CPUType), Architecture: contract.Architecture(t.Architecture),
		ManagedFirewall: true, Offers: []contract.Offer{}}
	everywhere := len(t.Locations) > 0
	var last time.Time
	for _, l := range t.Locations {
		where, d := place(l.Location), l.Deprecation
		if d == nil {
			everywhere = false
		} else if m.Deprecation == nil || d.UnavailableAfter.After(last) {
			m.Deprecation, last = leaving(d), d.UnavailableAfter
		}
		if only != "" && where != only {
			continue
		}
		offer := contract.Offer{Location: where, Available: &l.Available, Orderable: true, Deprecation: leaving(d)}
		if i := slices.IndexFunc(t.Pricings, func(p hcloud.ServerTypeLocationPricing) bool { return place(p.Location) == where }); i >= 0 {
			p := t.Pricings[i]
			offer.Hourly, offer.Monthly = money(p.Hourly.Net, p.Hourly.Gross), money(p.Monthly.Net, p.Monthly.Gross)
		}
		if d != nil && !d.UnavailableAfter.IsZero() && !d.UnavailableAfter.After(now) {
			offer.Orderable, offer.Reason = false, "Hetzner no longer sells this size here."
		}
		m.Offers = append(m.Offers, offer)
	}
	if !everywhere {
		m.Deprecation = nil
	}
	return m
}

func machines(ctx context.Context, c *protocol.Connection, p contract.MachinesParams) (contract.MachinesResult, error) {
	out := contract.MachinesResult{Machines: []contract.Machine{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := h.ServerType.All(ctx)
	types, err := all(ctx, found, err)
	for _, t := range types {
		if m := machine(t, p.Location, time.Now()); len(m.Offers) > 0 {
			out.Machines = append(out.Machines, m)
		}
	}
	return out, err
}

func otherPrices(ctx context.Context, c *protocol.Connection, p contract.PricesParams) (contract.PricesResult, error) {
	h, err := open(c)
	if err != nil {
		return contract.PricesResult{}, err
	}
	said, _, err := h.Pricing.Get(ctx)
	if err != nil {
		return contract.PricesResult{}, refusal(ctx, err)
	}
	perGb := said.Volume.PerGBMonthly
	out := contract.PricesResult{VATRate: said.VATRate, VolumePerGbMonth: money(perGb.Net, perGb.Gross)}
	for _, a := range said.PrimaryIPs {
		for _, one := range a.Pricings {
			if a.Type == "ipv4" && out.AddressPerHour == nil && (p.Location == "" || p.Location == one.Location) {
				out.AddressPerHour = money(one.Hourly.Net, one.Hourly.Gross)
				out.AddressPerMonth = money(one.Monthly.Net, one.Monthly.Gross)
			}
		}
	}
	return out, nil
}

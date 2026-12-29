package hetzner

import (
	"context"
	"slices"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

const currency = "EUR"

type amount struct {
	Net   string `json:"net"`
	Gross string `json:"gross"`
}

func (a *amount) money() *contract.Money {
	if a == nil || a.Net == "" {
		return nil
	}
	return &contract.Money{Net: a.Net, Gross: a.Gross, Currency: currency}
}

type deprecation struct {
	Announced   *time.Time `json:"announced"`
	Unavailable *time.Time `json:"unavailable_after"`
}

func (d *deprecation) said() *contract.Deprecation {
	if d == nil {
		return nil
	}
	return &contract.Deprecation{AnnouncedAt: d.Announced, UnavailableAt: d.Unavailable}
}

type price struct {
	Location string  `json:"location"`
	Hourly   *amount `json:"price_hourly"`
	Monthly  *amount `json:"price_monthly"`
}

type serverType struct {
	Name         string  `json:"name"`
	Description  string  `json:"description"`
	Cores        int     `json:"cores"`
	Memory       float64 `json:"memory"`
	Disk         int     `json:"disk"`
	StorageType  string  `json:"storage_type"`
	CPUType      string  `json:"cpu_type"`
	Architecture string  `json:"architecture"`
	Prices       []price `json:"prices"`
	Locations    []struct {
		Name        string       `json:"name"`
		Deprecation *deprecation `json:"deprecation"`
		Available   *bool        `json:"available"`
	} `json:"locations"`
}

// machine is named the way servers name it: that is what Flui saves.
func (t serverType) machine(only string, now time.Time) contract.Machine {
	m := contract.Machine{ID: t.Name, Name: t.Name, Description: t.Description, VCPU: t.Cores, MemoryGb: t.Memory,
		Disk: contract.Disk{Gb: t.Disk, Kind: t.StorageType}, CPU: t.CPUType, Architecture: contract.Architecture(t.Architecture),
		ManagedFirewall: true, Offers: []contract.Offer{}}
	leaving := len(t.Locations) > 0
	for _, l := range t.Locations {
		if l.Deprecation == nil {
			leaving = false
		} else if last := m.Deprecation; last == nil || later(l.Deprecation.Unavailable, last.UnavailableAt) {
			m.Deprecation = l.Deprecation.said()
		}
		if only != "" && l.Name != only {
			continue
		}
		offer := contract.Offer{Location: l.Name, Available: l.Available, Orderable: true, Deprecation: l.Deprecation.said()}
		if i := slices.IndexFunc(t.Prices, func(p price) bool { return p.Location == l.Name }); i >= 0 {
			offer.Hourly, offer.Monthly = t.Prices[i].Hourly.money(), t.Prices[i].Monthly.money()
		}
		if d := l.Deprecation; d != nil && d.Unavailable != nil && !d.Unavailable.After(now) {
			offer.Orderable, offer.Reason = false, "Hetzner no longer sells this size here."
		}
		m.Offers = append(m.Offers, offer)
	}
	if !leaving {
		m.Deprecation = nil
	}
	return m
}

func later(a, b *time.Time) bool { return a != nil && b != nil && a.After(*b) }

func machines(ctx context.Context, c *protocol.Connection, p contract.MachinesParams) (contract.MachinesResult, error) {
	out := contract.MachinesResult{Machines: []contract.Machine{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	types, err := all[serverType](ctx, h, "/server_types", "server_types", nil)
	for _, t := range types {
		if m := t.machine(p.Location, time.Now()); len(m.Offers) > 0 {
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
	var said struct {
		Pricing struct {
			VAT    string `json:"vat_rate"`
			Volume struct {
				PerGb *amount `json:"price_per_gb_month"`
			} `json:"volume"`
			Addresses []struct {
				Type   string  `json:"type"`
				Prices []price `json:"prices"`
			} `json:"primary_ips"`
		} `json:"pricing"`
	}
	if err := h.get(ctx, "/pricing", nil, &said); err != nil {
		return contract.PricesResult{}, err
	}
	out := contract.PricesResult{VATRate: said.Pricing.VAT, VolumePerGbMonth: said.Pricing.Volume.PerGb.money()}
	for _, a := range said.Pricing.Addresses {
		for _, one := range a.Prices {
			if a.Type == "ipv4" && out.AddressPerHour == nil && (p.Location == "" || p.Location == one.Location) {
				out.AddressPerHour = one.Hourly.money()
			}
		}
	}
	return out, nil
}

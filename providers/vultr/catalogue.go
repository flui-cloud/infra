package vultr

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

const (
	currency = "USD"
	// atOnce keeps a round over all the regions within Vultr's 30 calls a second.
	atOnce = 6
)

// families are the plans Flui can use, and whether their processors are
// shared. The others have a graphics card, are a whole machine, or start from
// a disk that has to be made first.
var families = map[string]string{"vc2": "shared", "vhf": "shared", "vhp": "shared", "voc": "dedicated"}

// price is what a plan costs, as Vultr writes it. The library knows the
// monthly price of most regions only.
type price struct {
	Monthly json.Number `json:"monthly_cost"`
	Hourly  json.Number `json:"hourly_cost"`
}

type priced struct {
	ID string `json:"id"`
	price
	Elsewhere map[string]price `json:"location_cost"`
}

func (p priced) in(region string) price {
	if other, ok := p.Elsewhere[region]; ok {
		return other
	}
	return p.price
}

func money(n json.Number) *contract.Money {
	if n == "" {
		return nil
	}
	return &contract.Money{Net: n.String(), Currency: currency}
}

func readPrices(body []byte) map[string]priced {
	var said struct {
		Plans []priced `json:"plans"`
	}
	out := map[string]priced{}
	if json.Unmarshal(body, &said) == nil {
		for _, p := range said.Plans {
			out[p.ID] = p
		}
	}
	return out
}

// usable leaves out what Flui cannot run on. A plan ending in -v6 has no IPv4
// address, and the one without a price is a trial with half a GB of memory.
func usable(p govultr.Plan) bool {
	return families[p.Type] != "" && p.Disk > 0 && p.MonthlyCost > 0 && (len(p.ID) < 3 || p.ID[len(p.ID)-3:] != "-v6")
}

func (a account) plans(ctx context.Context) ([]govultr.Plan, map[string]priced, error) {
	prices := map[string]priced{}
	all, err := every(ctx, func(ctx context.Context, o *govultr.ListOptions) ([]govultr.Plan, *govultr.Meta, *http.Response, error) {
		page, meta, res, err := a.Plan.List(ctx, "", o)
		if err == nil {
			for id, p := range readPrices(read(res)) {
				prices[id] = p
			}
		}
		return page, meta, res, err
	})
	all = slices.DeleteFunc(all, func(p govultr.Plan) bool { return !usable(p) })
	for _, p := range all {
		if one := prices[p.ID]; one.Monthly == "" && p.MonthlyCost > 0 {
			one.Monthly = json.Number(strconv.FormatFloat(float64(p.MonthlyCost), 'f', -1, 32))
			prices[p.ID] = one
		}
	}
	return all, prices, err
}

// available are the plans there is room for in each region. The list of plans
// names regions that have none left.
func (a account) available(ctx context.Context, regions []string) (map[string][]string, error) {
	out, slots := map[string][]string{}, make(chan struct{}, atOnce)
	var mu sync.Mutex
	_, err := module.Everywhere(ctx, regions, func(ctx context.Context, region string) (none, error) {
		slots <- struct{}{}
		defer func() { <-slots }()
		if ctx.Err() != nil {
			return none{}, ctx.Err()
		}
		found, err := asked(ctx, func(ctx context.Context) (*govultr.PlanAvailability, *http.Response, error) {
			return a.Region.Availability(ctx, region, "")
		})
		if err != nil {
			return none{}, err
		}
		mu.Lock()
		defer mu.Unlock()
		out[region] = found.AvailablePlans
		return none{}, nil
	})
	return out, err
}

func machines(ctx context.Context, c *protocol.Connection, p contract.MachinesParams) (contract.MachinesResult, error) {
	out := contract.MachinesResult{Machines: []contract.Machine{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	plans, prices, err := a.plans(ctx)
	if err != nil {
		return out, err
	}
	var room map[string][]string
	if p.Live {
		if room, err = a.available(ctx, regionsOf(plans, p.Location)); err != nil {
			return out, err
		}
	}
	for _, plan := range plans {
		m := contract.Machine{ID: plan.ID, Name: plan.ID, VCPU: plan.VCPUCount, MemoryGb: float64(plan.RAM) / 1024,
			Disk: contract.Disk{Gb: plan.Disk, Kind: "local"}, CPU: families[plan.Type], Architecture: contract.X86, ManagedFirewall: true, Offers: []contract.Offer{}}
		for _, region := range regionsOf([]govultr.Plan{plan}, p.Location) {
			cost := prices[plan.ID].in(region)
			offer := contract.Offer{Location: region, Zones: []string{region}, Hourly: money(cost.Hourly), Monthly: money(cost.Monthly), Orderable: true}
			if p.Live {
				offer.Available = new(slices.Contains(room[region], plan.ID))
			}
			m.Offers = append(m.Offers, offer)
		}
		if len(m.Offers) > 0 {
			out.Machines = append(out.Machines, m)
		}
	}
	return out, nil
}

func regionsOf(plans []govultr.Plan, only string) []string {
	out := []string{}
	for _, p := range plans {
		for _, l := range p.Locations {
			if !slices.Contains(out, l) && (only == "" || l == only) {
				out = append(out, l)
			}
		}
	}
	slices.Sort(out)
	return out
}

// Vultr has two kinds of volume the library can ask for. The slow one is
// everywhere the fast one is not.
const (
	fast, slow           = "high_perf", "storage_opt"
	fastPrice, slowPrice = "0.10", "0.018"
	fastOption           = "block_storage_high_perf"
	slowOption           = "block_storage_storage_opt"
)

// volumeKind is the best kind of volume a region has.
func (a account) volumeKind(ctx context.Context, region string) (string, error) {
	regions, err := every(ctx, a.Region.List)
	if err != nil {
		return "", err
	}
	for _, r := range regions {
		if r.ID != region {
			continue
		}
		switch {
		case slices.Contains(r.Options, fastOption):
			return fast, nil
		case slices.Contains(r.Options, slowOption):
			return slow, nil
		}
		return "", protocol.Invalid("volumes", "Vultr has no volumes in %s.", region)
	}
	return "", protocol.Invalid("location", "%q is not a region of Vultr.", region)
}

// otherPrices are the published ones of December 2026: no call the library
// knows says them.
func otherPrices(ctx context.Context, c *protocol.Connection, p contract.PricesParams) (contract.PricesResult, error) {
	a, err := open(c)
	if err != nil || p.Location == "" {
		return contract.PricesResult{}, err
	}
	kind, err := a.volumeKind(ctx, p.Location)
	if protocol.Is(err, protocol.InvalidRequest) {
		return contract.PricesResult{}, nil
	}
	if err != nil {
		return contract.PricesResult{}, err
	}
	cost := fastPrice
	if kind == slow {
		cost = slowPrice
	}
	return contract.PricesResult{VolumePerGbMonth: &contract.Money{Net: cost, Currency: currency}}, nil
}

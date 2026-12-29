package google

import (
	"context"
	"math/big"
	"regexp"
	"strings"
	"sync"
	"time"

	"google.golang.org/api/cloudbilling/v1"
	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

const (
	// engine is how Compute Engine is called in the price list, for everybody.
	engine       = "services/6F81-5844-456A"
	pricesFor    = 12 * time.Hour
	pricesWithin = 5 * time.Minute
	pricesPage   = 5000
)

// Google sells processors and memory by family and by region, and says which
// is which only in words.
var (
	aPart     = regexp.MustCompile(`^([A-Z]\d[A-Z]?) (?:AMD |Arm )?Instance (Core|Ram) running in `)
	aDisk     = regexp.MustCompile(`^Balanced PD Capacity(?: in .+)?$`)
	anAddress = regexp.MustCompile(`^External IP Charge on a Standard VM$`)
)

// shares are the processors a small machine is billed for, of the two it has.
var shares = map[string]*big.Rat{"e2-micro": big.NewRat(1, 4), "e2-small": big.NewRat(1, 2), "e2-medium": big.NewRat(1, 1)}

// priceList is by what and by region. A price said twice in two ways is left
// out: better none than a wrong one.
type priceList struct {
	of map[string]*big.Rat
}

func (l *priceList) add(what string, regions []string, price *big.Rat) {
	for _, region := range regions {
		key := what + " " + region
		if had, there := l.of[key]; there && (had == nil || had.Cmp(price) != 0) {
			l.of[key] = nil
			continue
		}
		l.of[key] = price
	}
}

func (l *priceList) get(what, region string) *big.Rat {
	if l == nil {
		return nil
	}
	return l.of[what+" "+region]
}

func (l *priceList) money(what, region string) *contract.Money { return dollars(l.get(what, region)) }

func dollars(price *big.Rat) *contract.Money {
	if price == nil || price.Sign() <= 0 {
		return nil
	}
	return &contract.Money{Net: strings.TrimRight(strings.TrimRight(price.FloatString(9), "0"), "."), Currency: "USD"}
}

func (l *priceList) machine(t *compute.MachineType, region string) *contract.Money {
	core, ram := l.get(family(t.Name)+" Core", region), l.get(family(t.Name)+" Ram", region)
	if core == nil || ram == nil {
		return nil
	}
	cores := shares[t.Name]
	if cores == nil {
		cores = big.NewRat(t.GuestCpus, 1)
	}
	sum := new(big.Rat).Mul(core, cores)
	return dollars(sum.Add(sum, new(big.Rat).Mul(ram, big.NewRat(t.MemoryMb, 1024))))
}

// known sorts one line of the price list, or says it is of no use.
func known(s *cloudbilling.Sku) (what string, regions []string) {
	if s.Category == nil || s.Category.UsageType != "OnDemand" {
		return "", nil
	}
	if m := aPart.FindStringSubmatch(s.Description); m != nil {
		return strings.ToLower(m[1]) + " " + m[2], s.ServiceRegions
	}
	switch {
	case aDisk.MatchString(s.Description):
		return "disk", s.ServiceRegions
	case anAddress.MatchString(s.Description):
		return "address", []string{""}
	}
	return "", nil
}

// price is the last step of a line: the ones before it are what Google gives
// for free.
func price(s *cloudbilling.Sku) *big.Rat {
	if len(s.PricingInfo) == 0 || s.PricingInfo[0].PricingExpression == nil {
		return nil
	}
	var out *big.Rat
	from := -1.0
	for _, r := range s.PricingInfo[0].PricingExpression.TieredRates {
		if r.UnitPrice != nil && r.UnitPrice.CurrencyCode == "USD" && r.StartUsageAmount > from {
			from = r.StartUsageAmount
			out = new(big.Rat).Add(big.NewRat(r.UnitPrice.Units, 1), big.NewRat(r.UnitPrice.Nanos, 1e9))
		}
	}
	return out
}

func (a account) readPrices(ctx context.Context) (*priceList, error) {
	out := &priceList{of: map[string]*big.Rat{}}
	err := a.billing.Services.Skus.List(engine).CurrencyCode("USD").PageSize(pricesPage).
		Fields("nextPageToken", "skus(description,category/usageType,serviceRegions,pricingInfo/pricingExpression/tieredRates)").
		Pages(ctx, func(p *cloudbilling.ListSkusResponse) error {
			for _, s := range p.Skus {
				if what, regions := known(s); what != "" {
					if amount := price(s); amount != nil {
						out.add(what, regions, amount)
					}
				}
			}
			return nil
		})
	return out, said(err)
}

// reading is the price list on its way.
type reading struct {
	done chan struct{}
	list *priceList
	err  error
	at   time.Time
}

func (r *reading) stale() bool {
	select {
	case <-r.done:
		return r.err != nil || time.Since(r.at) > pricesFor
	default:
		return false
	}
}

var (
	readings = map[string]*reading{}
	reads    sync.Mutex
)

// list is long: it goes on being read when who asked for it had no more time,
// so that asking again finds it.
func (a account) list(ctx context.Context) (*priceList, error) {
	reads.Lock()
	r := readings[a.who]
	if r == nil || r.stale() {
		r = &reading{done: make(chan struct{})}
		readings[a.who] = r
		go func() {
			ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), pricesWithin)
			defer stop()
			r.list, r.err = a.readPrices(ctx)
			r.at = time.Now()
			close(r.done)
		}()
	}
	reads.Unlock()
	select {
	case <-r.done:
		return r.list, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// prices are missing when this account may not read them. The machines are
// listed all the same: connection.check says why.
func (a account) prices(ctx context.Context) (*priceList, error) {
	out, err := a.list(ctx)
	if protocol.Is(err, protocol.PermissionDenied) {
		return nil, nil
	}
	return out, err
}

func otherPrices(ctx context.Context, c *protocol.Connection, p contract.PricesParams) (contract.PricesResult, error) {
	var out contract.PricesResult
	a, err := open(c)
	if err != nil {
		return out, err
	}
	l, err := a.prices(ctx)
	out.VolumePerGbMonth = l.money("disk", regionOf(p.Location))
	out.AddressPerHour = l.money("address", "")
	return out, err
}

func (a account) mayReadPrices(ctx context.Context) (bool, error) {
	_, err := a.billing.Services.Skus.List(engine).PageSize(1).Fields("nextPageToken").Context(ctx).Do()
	if err = said(err); protocol.Is(err, protocol.PermissionDenied) {
		return false, nil
	}
	return true, err
}

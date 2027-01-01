package azure

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const (
	currency     = "EUR"
	pricesFrom   = "2023-01-01-preview"
	pricesFor    = 12 * time.Hour
	pricesWithin = 10 * time.Minute
	// pricesSoon is how long whoever asks waits for a list being read.
	pricesSoon = 15 * time.Second
	// breath is how long to leave the price list alone when it does not say.
	breath  = 5 * time.Second
	maxPage = 16 << 20
	// tier is the size of the volume whose price is read: Azure bills a volume
	// as the next of a few sizes, and this one is in the middle.
	tier = 128

	// without leaves out what would only be thrown away: four lines in five.
	without = " and contains(skuName,'Spot') eq false and contains(skuName,'Low Priority') eq false and contains(productName,'Windows') eq false"

	volumeLine  = "E10 LRS Disk"
	addressLine = "Standard IPv4 Static Public IP"
	trafficLine = "Standard Data Transfer Out"
	// ordinary is how the price list calls traffic that nobody asked to send
	// another way.
	ordinary = "Rtn Preference: MGN"
)

// priced is one line of the price list, which anybody can read.
type priced struct {
	Price    json.Number `json:"retailPrice"`
	From     float64     `json:"tierMinimumUnits"`
	Machine  string      `json:"armSkuName"`
	Meter    string      `json:"meterName"`
	Sku      string      `json:"skuName"`
	Product  string      `json:"productName"`
	Unit     string      `json:"unitOfMeasure"`
	Kind     string      `json:"type"`
	Currency string      `json:"currencyCode"`
}

// what a line is the price of, or nothing when it is of no use. The same
// machine has a line for Windows, for the ones that can be taken back, and for
// another service that uses it.
func (p priced) what() string {
	if p.Kind != "Consumption" || p.Currency != currency {
		return ""
	}
	switch {
	case p.Unit == "1 Hour" && aMachine.MatchString(p.Machine):
		for _, other := range []string{"Windows", "Cloud Services", "CloudServices", "Dedicated Host"} {
			if strings.Contains(p.Product, other) {
				return ""
			}
		}
		if strings.Contains(p.Sku, "Spot") || strings.Contains(p.Sku, "Low Priority") {
			return ""
		}
		return p.Machine
	case p.Meter == volumeLine && p.Unit == "1/Month", p.Meter == addressLine && p.Unit == "1 Hour":
		return p.Meter
	case p.Meter == trafficLine && p.Product == ordinary && p.Unit == "1 GB":
		return p.Meter
	}
	return ""
}

// priceList is of one region. A price said twice in two ways is left out:
// better none than a wrong one.
type priceList struct {
	of   map[string]*big.Rat
	from map[string]float64
}

func (l *priceList) add(p priced) {
	what := p.what()
	price, ok := new(big.Rat).SetString(p.Price.String())
	// Free is only the first part of something that has a price later.
	if what == "" || !ok || price.Sign() <= 0 {
		return
	}
	had, there := l.of[what]
	switch {
	case !there || p.From < l.from[what]:
		l.of[what], l.from[what] = price, p.From
	case p.From == l.from[what] && (had == nil || had.Cmp(price) != 0):
		l.of[what] = nil
	}
}

func (l *priceList) money(what string) *contract.Money {
	if l == nil {
		return nil
	}
	return euros(l.of[what])
}

func euros(price *big.Rat) *contract.Money {
	if price == nil {
		return nil
	}
	return &contract.Money{Net: strings.TrimRight(strings.TrimRight(price.FloatString(9), "0"), "."), Currency: currency}
}

func (a account) priceQuery(filter string) string {
	return a.prices + "/api/retail/prices?" + url.Values{"api-version": {pricesFrom}, "currencyCode": {"'" + currency + "'"}, "$filter": {filter}}.Encode()
}

func (a account) readPrices(ctx context.Context, region string) (*priceList, error) {
	out := &priceList{of: map[string]*big.Rat{}, from: map[string]float64{}}
	where := "armRegionName eq '" + region + "' and priceType eq 'Consumption' and "
	for _, filter := range []string{"serviceName eq 'Virtual Machines'" + without, "(meterName eq '" + volumeLine + "' or meterName eq '" + addressLine + "' or meterName eq '" + trafficLine + "')"} {
		next := a.priceQuery(where + filter)
		for next != "" {
			items, after, err := patiently(ctx, next)
			if err != nil {
				return nil, err
			}
			for _, one := range items {
				out.add(one)
			}
			if next = after; next != "" && !strings.HasPrefix(next, a.prices+"/") && !strings.HasPrefix(next, a.prices+":443/") {
				return nil, unread
			}
		}
	}
	if len(out.of) == 0 {
		return nil, unread
	}
	return out, nil
}

var unread = protocol.Errorf(protocol.Unavailable, "The price list of Azure could not be read.")

// tooOften is the price list asking to be left alone: it answers a handful of
// pages a minute, to the whole computer.
type tooOften struct{ wait time.Duration }

func (t *tooOften) Error() string { return unread.Error() }

// turn is for one page at a time, so that a wait is respected by every region.
var turn = make(chan struct{}, 1)

func patiently(ctx context.Context, address string) ([]priced, string, error) {
	select {
	case turn <- struct{}{}:
		defer func() { <-turn }()
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	for {
		items, next, err := pricePage(ctx, address)
		var busy *tooOften
		if !errors.As(err, &busy) {
			return items, next, err
		}
		select {
		case <-time.After(busy.wait):
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
}

func pricePage(ctx context.Context, address string) ([]priced, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, "", unread
	}
	answer, err := rest.Web.Do(req)
	if err != nil {
		return nil, "", rest.Unreached(err)
	}
	defer answer.Body.Close()
	var page struct {
		Items []priced `json:"Items"`
		Next  string   `json:"NextPageLink"`
	}
	if answer.StatusCode == http.StatusTooManyRequests {
		return nil, "", &tooOften{cmp.Or(rest.Wait(answer.Header), breath)}
	}
	if answer.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(answer.Body, maxPage)).Decode(&page) != nil {
		return nil, "", unread
	}
	return page.Items, page.Next, nil
}

// reading is the price list of a region on its way.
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

// list goes on being read when who asked for it had no more time, so that
// asking again finds it.
func (a account) list(ctx context.Context, region string) (*priceList, error) {
	key := a.prices + " " + region
	reads.Lock()
	r := readings[key]
	if r == nil || r.stale() {
		r = &reading{done: make(chan struct{})}
		readings[key] = r
		go func() {
			ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), pricesWithin)
			defer stop()
			r.list, r.err = a.readPrices(ctx, region)
			r.at = time.Now()
			close(r.done)
		}()
	}
	reads.Unlock()
	select {
	case <-r.done:
		return r.list, r.err
	case <-time.After(pricesSoon):
		return nil, unread
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// pricesIn are missing when the list cannot be read: the machines are there all
// the same, and connection.check says so.
func (a account) pricesIn(ctx context.Context, region string) (*priceList, error) {
	out, err := a.list(ctx, region)
	if err != nil {
		return nil, ctx.Err()
	}
	return out, nil
}

func otherPrices(ctx context.Context, c *protocol.Connection, p contract.PricesParams) (contract.PricesResult, error) {
	var out contract.PricesResult
	a, err := open(c)
	if err != nil {
		return out, err
	}
	region := regionOf(p.Location)
	if region == "" {
		return out, protocol.Invalid("location", "In Azure prices are by region. Say which one.")
	}
	if region != named(region) {
		return out, protocol.Invalid("location", "%q is not a region of Azure.", p.Location)
	}
	l, err := a.list(ctx, region)
	if err != nil {
		return out, err
	}
	if whole := l.of[volumeLine]; whole != nil {
		out.VolumePerGbMonth = euros(new(big.Rat).Quo(whole, big.NewRat(tier, 1)))
	}
	out.AddressPerHour, out.OutboundTrafficPer = l.money(addressLine), l.money(trafficLine)
	return out, nil
}

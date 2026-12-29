package oracle

import (
	"context"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const (
	// publicList is the price list Oracle publishes for everybody. It is the same
	// in all regions, but for what goes out to the internet.
	publicList  = "https://apexapps.oracle.com/pls/apex/cetools/api/v1/products/?currencyCode=EUR"
	currency    = "EUR"
	maxList     = 16 << 20
	pricesFor   = 12 * time.Hour
	storagePart = "B91961"
	speedPart   = "B91962"
)

// outbound is what a GB to the internet costs, by where it leaves from.
var outbound = map[string]string{"eu": "B88327", "uk": "B88327", "us": "B88327", "ca": "B88327", "ap": "B93455", "sa": "B93455", "me": "B93456", "af": "B93456", "il": "B93456"}

// priceList is by part, the name Oracle has for what it sells.
type priceList map[string]*big.Rat

type product struct {
	Part   string `json:"partNumber"`
	Places []struct {
		Currency string `json:"currencyCode"`
		Prices   []tier `json:"prices"`
	} `json:"currencyCodeLocalizations"`
}

type tier struct {
	Model string      `json:"model"`
	Value json.Number `json:"value"`
	From  json.Number `json:"rangeMin"`
}

// price is the last step: the ones before it are what is free.
func (p product) price() *big.Rat {
	var out, from *big.Rat
	for _, in := range p.Places {
		for _, t := range in.Prices {
			amount, known := new(big.Rat).SetString(t.Value.String())
			if in.Currency != currency || t.Model != "PAY_AS_YOU_GO" || !known {
				continue
			}
			start, ranged := new(big.Rat).SetString(t.From.String())
			if !ranged {
				start = new(big.Rat)
			}
			if from == nil || start.Cmp(from) > 0 {
				out, from = amount, start
			}
		}
	}
	return out
}

var priceLists module.Remembered[priceList]

// prices are missing when the list cannot be read: the machines are there all
// the same, and connection.check says so.
func (a account) prices(ctx context.Context) priceList {
	out, err := a.list(ctx)
	if err != nil {
		return nil
	}
	return out
}

func (a account) list(ctx context.Context) (priceList, error) {
	address := publicList
	if a.endpoint != "" {
		address = a.endpoint + "/prices"
	}
	return priceLists.Get(address, pricesFor, func() (priceList, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return nil, err
		}
		answer, err := rest.Web.Do(req)
		if err != nil {
			return nil, rest.Unreached(err)
		}
		defer answer.Body.Close()
		var found struct {
			Items []product `json:"items"`
		}
		if answer.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(answer.Body, maxList)).Decode(&found) != nil || len(found.Items) == 0 {
			return nil, protocol.Errorf(protocol.Unavailable, "The price list of Oracle Cloud could not be read.")
		}
		out := priceList{}
		for _, p := range found.Items {
			if amount := p.price(); amount != nil {
				out[p.Part] = amount
			}
		}
		return out, nil
	})
}

func euros(price *big.Rat) *contract.Money {
	if price == nil || price.Sign() <= 0 {
		return nil
	}
	return &contract.Money{Net: strings.TrimRight(strings.TrimRight(price.FloatString(9), "0"), "."), Currency: currency}
}

// some is an amount of one part.
type some struct {
	part  string
	times int
}

// sum is nothing when the price of a part is not known.
func (l priceList) sum(parts ...some) *contract.Money {
	total := new(big.Rat)
	for _, one := range parts {
		price := l[one.part]
		if price == nil {
			return nil
		}
		total.Add(total, new(big.Rat).Mul(price, big.NewRat(int64(one.times), 1)))
	}
	return euros(total)
}

func (l priceList) machine(p profile) *contract.Money {
	return l.sum(some{p.core, p.cores()}, some{p.ram, p.memory})
}

func otherPrices(ctx context.Context, c *protocol.Connection, p contract.PricesParams) (contract.PricesResult, error) {
	var out contract.PricesResult
	a, err := open(c)
	if err != nil {
		return out, err
	}
	l, err := a.list(ctx)
	out.VolumePerGbMonth = l.sum(some{storagePart, 1}, some{speedPart, units})
	if from, _, _ := strings.Cut(regionOf(p.Location), "-"); outbound[from] != "" {
		out.OutboundTrafficPer = euros(l[outbound[from]])
	}
	return out, err
}

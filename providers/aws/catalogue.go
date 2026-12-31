package aws

import (
	"cmp"
	"context"
	"encoding/json"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/pricing"
	"github.com/aws/aws-sdk-go-v2/service/pricing/types"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// families are the general machines. The rest is for graphics, storage or
// special processors, and costs accordingly.
var (
	families  = []string{"t*", "m*", "c*", "r*"}
	general   = regexp.MustCompile(`^[tmcr]\d`)
	leastMiB  = 1024
	pricesFor = 12 * time.Hour
	typesFor  = time.Hour
	// atOnce keeps the price service from asking to slow down.
	atOnce = make(chan struct{}, 6)
)

type offered struct {
	types []aws.InstanceType
	zones map[string][]string
}

// in are the machines one zone has, or all of them when none is named.
func (o offered) in(zone string) []aws.InstanceType {
	if zone == "" {
		return o.types
	}
	return slices.DeleteFunc(slices.Clone(o.types), func(t aws.InstanceType) bool { return !slices.Contains(o.zones[t.Name], zone) })
}

var knownTypes module.Remembered[offered]

func (a account) machines(ctx context.Context, region string) (offered, error) {
	return knownTypes.Get(a.who()+region, typesFor, func() (offered, error) {
		r := a.in(region)
		out := offered{zones: map[string][]string{}}
		types, err := r.InstanceTypes(ctx, aws.Where("instance-type", families...), aws.Where("current-generation", "true"), aws.Where("bare-metal", "false"))
		if err != nil {
			return out, err
		}
		places, err := r.Offerings(ctx, aws.Where("instance-type", families...))
		if err != nil {
			return out, err
		}
		for _, p := range places {
			out.zones[p.Type] = append(out.zones[p.Type], p.Place)
		}
		for _, t := range types {
			if general.MatchString(t.Name) && t.MemoryMiB >= leastMiB && len(out.zones[t.Name]) > 0 {
				slices.Sort(out.zones[t.Name])
				out.types = append(out.types, t)
			}
		}
		return out, nil
	})
}

func machines(ctx context.Context, c *protocol.Connection, p contract.MachinesParams) (contract.MachinesResult, error) {
	out := contract.MachinesResult{Machines: []contract.Machine{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	regions, err := a.asked(ctx, p.Location)
	if err != nil {
		return out, err
	}
	zone, trial := zoneOf(p.Location), a.plan(ctx).Kind == contract.AccountTrial
	type answer struct {
		offered
		prices map[string]*contract.Money
	}
	found, err := module.Everywhere(ctx, regions, func(ctx context.Context, region string) (answer, error) {
		there, err := a.machines(ctx, region)
		if err != nil {
			return answer{}, err
		}
		prices, err := a.prices(ctx, region)
		return answer{there, prices}, err
	})
	if err != nil {
		return out, err
	}
	byName := map[string]*contract.Machine{}
	for i, region := range regions {
		for _, t := range found[i].in(zone) {
			if byName[t.Name] == nil {
				byName[t.Name] = describeType(t)
			}
			m := byName[t.Name]
			m.Offers = append(m.Offers, offerOf(t, region, found[i].zones[t.Name], found[i].prices[t.Name], trial))
		}
	}
	for _, m := range byName {
		out.Machines = append(out.Machines, *m)
	}
	slices.SortFunc(out.Machines, func(x, y contract.Machine) int {
		return cmp.Or(cost(x).Cmp(cost(y)), cmp.Compare(x.MemoryGb, y.MemoryGb), cmp.Compare(x.VCPU, y.VCPU), strings.Compare(x.ID, y.ID))
	})
	return out, nil
}

func offerOf(t aws.InstanceType, region string, zones []string, price *contract.Money, trial bool) contract.Offer {
	offer := contract.Offer{Location: region, Zones: zones, Hourly: price, Orderable: !trial || t.FreeTier}
	if !offer.Orderable {
		offer.Reason = "The free plan of AWS does not include this machine."
	}
	return offer
}

// asked are the regions a question is about: the one it names, or all.
func (a account) asked(ctx context.Context, place string) ([]string, error) {
	if place == "" {
		return a.regions(ctx)
	}
	r, _, err := a.resolve(ctx, "location", place)
	return []string{r.Name}, err
}

// cost puts a machine without a price last.
func cost(m contract.Machine) *big.Rat {
	for _, o := range m.Offers {
		if o.Hourly != nil {
			if r, ok := new(big.Rat).SetString(o.Hourly.Net); ok {
				return r
			}
		}
	}
	return big.NewRat(1<<40, 1)
}

func describeType(t aws.InstanceType) *contract.Machine {
	m := &contract.Machine{ID: t.Name, Name: t.Name, VCPU: t.VCPU, MemoryGb: float64(t.MemoryMiB) / 1024, Disk: contract.Disk{Gb: defaultDisk, Kind: "network"},
		CPU: "dedicated", Architecture: contract.X86, ManagedFirewall: true, Offers: []contract.Offer{}}
	if t.Burstable {
		m.CPU = "shared"
	}
	if slices.Contains(t.Archs, "arm64") {
		m.Architecture = contract.ARM
	}
	return m
}

// Prices

type term struct {
	Dimensions map[string]struct {
		Unit  string            `json:"unit"`
		Price map[string]string `json:"pricePerUnit"`
	} `json:"priceDimensions"`
}

type product struct {
	Product struct {
		Attributes map[string]string `json:"attributes"`
	} `json:"product"`
	Terms struct {
		OnDemand map[string]term `json:"OnDemand"`
	} `json:"terms"`
}

func (p product) price(unit string) *contract.Money {
	for _, t := range p.Terms.OnDemand {
		for _, d := range t.Dimensions {
			if usd := d.Price["USD"]; d.Unit == unit && usd != "" {
				if r, ok := new(big.Rat).SetString(usd); ok && r.Sign() > 0 {
					return &contract.Money{Net: trim(usd), Currency: "USD"}
				}
			}
		}
	}
	return nil
}

func trim(number string) string {
	if strings.Contains(number, ".") {
		number = strings.TrimRight(strings.TrimRight(number, "0"), ".")
	}
	return number
}

// The services of the price list, as AWS names them.
const (
	theServers = "AmazonEC2"
	theNetwork = "AmazonVPC"
)

func (a account) products(ctx context.Context, service string, filters map[string]string, most int) ([]product, error) {
	atOnce <- struct{}{}
	defer func() { <-atOnce }()
	ask := &pricing.GetProductsInput{ServiceCode: &service, FormatVersion: new("aws_v1"), MaxResults: new(int32(most))}
	for _, k := range sorted(filters) {
		ask.Filters = append(ask.Filters, types.Filter{Type: types.FilterTypeTermMatch, Field: &k, Value: new(filters[k])})
	}
	out, prices := []product{}, a.Pricing()
	for {
		page, err := aws.Ask(ctx, prices.GetProducts, ask)
		if err != nil {
			return nil, err
		}
		for _, text := range page.PriceList {
			var p product
			if json.Unmarshal([]byte(text), &p) == nil {
				out = append(out, p)
			}
		}
		if ask.NextToken = page.NextToken; page.NextToken == nil || *page.NextToken == "" || most == 1 {
			return out, nil
		}
	}
}

var knownPrices module.Remembered[map[string]*contract.Money]

// prices are per hour, by machine. Without the permission to read them the
// machines are still listed, with no price: connection.check says why.
func (a account) prices(ctx context.Context, region string) (map[string]*contract.Money, error) {
	out, err := knownPrices.Get(a.who()+region, pricesFor, func() (map[string]*contract.Money, error) {
		found, err := a.products(ctx, theServers, map[string]string{"regionCode": region, "operatingSystem": "Linux", "tenancy": "Shared", "preInstalledSw": "NA",
			"capacitystatus": "Used", "marketoption": "OnDemand"}, 100)
		out := map[string]*contract.Money{}
		for _, p := range found {
			if m := p.price("Hrs"); m != nil {
				out[p.Product.Attributes["instanceType"]] = m
			}
		}
		return out, err
	})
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
	region := regionOf(p.Location)
	if region == "" {
		region = home
	}
	found, err := a.products(ctx, theServers, map[string]string{"regionCode": region, "volumeApiName": "gp3", "productFamily": "Storage"}, 100)
	if protocol.Is(err, protocol.PermissionDenied) {
		return out, nil
	}
	for _, one := range found {
		if m := one.price("GB-Mo"); m != nil {
			out.VolumePerGbMonth = m
		}
	}
	if err != nil {
		return out, err
	}
	found, err = a.products(ctx, theNetwork, map[string]string{"regionCode": region, "group": "VPCPublicIPv4Address"}, 100)
	for _, one := range found {
		if m := one.price("Hrs"); m != nil && strings.HasSuffix(one.Product.Attributes["usagetype"], ":InUseAddress") {
			out.AddressPerHour = m
		}
	}
	return out, err
}

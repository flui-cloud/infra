package ovh

import (
	"context"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
)

const (
	priceList    = "https://eu.api.ovh.com/v1/order/catalog/public/cloud"
	hourlySuffix = ".consumption"
	volumePlan   = "volume.classic.consumption"
	hoursInMonth = 730
	keepPrices   = 10 * time.Minute
	maxPriceList = 64 << 20
)

var (
	// linux leaves out Windows machines and the ones with a disk of another size.
	linux = regexp.MustCompile(`^[a-z0-9]+-\d+$`)
	// notOffered are machines with a graphics card, which Flui cannot use yet and
	// which cost thousands, and a line OVHcloud still lists but no longer sells.
	// The price list says which have a card; the names are for a machine a
	// region has and the list does not.
	notOffered = []string{"a10-", "a100-", "b300-", "g1-", "g2-", "g3-", "h100-", "h200-", "l4-", "l40s-", "rtx5000-", "t1-", "t2-", "s1-"}
)

func offered(name string) bool {
	return linux.MatchString(name) && !slices.ContainsFunc(notOffered, func(p string) bool { return strings.HasPrefix(name, p) })
}

type priced struct {
	name         string
	vcpu, memory int
	disk         int
	shared       bool
	hourly       *contract.Money
	regions      []string
}

type prices struct {
	machines map[string]priced
	order    []string
	graphics map[string]bool
	volume   *contract.Money
	vat      string
}

type listing struct {
	Locale struct {
		Currency string      `json:"currencyCode"`
		Tax      json.Number `json:"taxRate"`
	} `json:"locale"`
	Addons []json.RawMessage `json:"addons"`
}

type addon struct {
	Plan     string `json:"planCode"`
	Pricings []struct {
		Price int64 `json:"price"`
	} `json:"pricings"`
	Configurations []struct {
		Name   string   `json:"name"`
		Values []string `json:"values"`
	} `json:"configurations"`
	Blobs struct {
		Commercial struct {
			Kind string `json:"brickSubtype"`
		} `json:"commercial"`
		Technical struct {
			Name string `json:"name"`
			CPU  struct {
				Cores float64 `json:"cores"`
			} `json:"cpu"`
			Memory struct {
				Size float64 `json:"size"`
			} `json:"memory"`
			Storage struct {
				Disks []struct {
					Capacity float64 `json:"capacity"`
					Number   int     `json:"number"`
				} `json:"disks"`
			} `json:"storage"`
			GPU struct {
				Model string `json:"model"`
			} `json:"gpu"`
		} `json:"technical"`
	} `json:"blobs"`
}

// money turns the list's integers, hundred-millionths of a unit, into an exact
// amount.
func money(units *big.Rat, currency string) *contract.Money {
	text := strings.TrimRight(new(big.Rat).Quo(units, big.NewRat(100_000_000, 1)).FloatString(8), "0")
	return &contract.Money{Net: strings.TrimRight(text, "."), Currency: currency}
}

func readPrices(raw io.Reader) (*prices, error) {
	var l listing
	if err := json.NewDecoder(raw).Decode(&l); err != nil {
		return nil, protocol.Errorf(protocol.Unavailable, "OVHcloud's price list could not be read.")
	}
	out := &prices{machines: map[string]priced{}, graphics: map[string]bool{}, vat: l.Locale.Tax.String()}
	for _, raw := range l.Addons {
		var a addon
		// The list sells far more than servers. One product written in a new way
		// must not hide the others.
		if json.Unmarshal(raw, &a) != nil || len(a.Pricings) == 0 {
			continue
		}
		price := big.NewRat(a.Pricings[0].Price, 1)
		if a.Plan == volumePlan {
			out.volume = money(price.Mul(price, big.NewRat(hoursInMonth, 1)), l.Locale.Currency)
			continue
		}
		if a.Blobs.Technical.GPU.Model != "" {
			out.graphics[strings.TrimSuffix(a.Plan, hourlySuffix)] = true
			continue
		}
		if p, sold := a.machine(price, l.Locale.Currency); sold {
			out.machines[p.name] = p
			out.order = append(out.order, p.name)
		}
	}
	if len(out.machines) == 0 {
		return nil, protocol.Errorf(protocol.Unavailable, "OVHcloud's price list is empty.")
	}
	return out, nil
}

// machine reads a product that is one Flui can use.
func (a addon) machine(price *big.Rat, currency string) (priced, bool) {
	name, hourly := strings.CutSuffix(a.Plan, hourlySuffix)
	t := a.Blobs.Technical
	if !hourly || !offered(name) || t.CPU.Cores == 0 || t.Memory.Size == 0 {
		return priced{}, false
	}
	p := priced{name: name, vcpu: int(t.CPU.Cores), memory: int(t.Memory.Size), shared: a.Blobs.Commercial.Kind == "discovery"}
	// A machine announced and not yet priced is listed at zero.
	if price.Sign() > 0 {
		p.hourly = money(price, currency)
	}
	for _, d := range t.Storage.Disks {
		p.disk += int(d.Capacity) * max(d.Number, 1)
	}
	for _, c := range a.Configurations {
		if c.Name == "region" {
			p.regions = c.Values
		}
	}
	return p, true
}

var kept struct {
	sync.Mutex
	address string
	at      time.Time
	prices  *prices
}

func getPrices(ctx context.Context, c *protocol.Connection) (*prices, error) {
	address := setting(c, "priceListUrl", priceList) + "?ovhSubsidiary=" + url.QueryEscape(setting(c, "subsidiary", "FR"))
	kept.Lock()
	defer kept.Unlock()
	if kept.address == address && time.Since(kept.at) < keepPrices {
		return kept.prices, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, protocol.Invalid("priceListUrl", "The address of the price list is not valid.")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, protocol.Errorf(protocol.Unavailable, "OVHcloud's price list could not be reached.")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, protocol.Errorf(protocol.Unavailable, "OVHcloud's price list answered %d.", res.StatusCode)
	}
	p, err := readPrices(io.LimitReader(res.Body, maxPriceList))
	if err != nil {
		return nil, err
	}
	kept.address, kept.at, kept.prices = address, time.Now(), p
	return p, nil
}

func machines(ctx context.Context, c *protocol.Connection, p contract.MachinesParams) (contract.MachinesResult, error) {
	out := contract.MachinesResult{Machines: []contract.Machine{}}
	list, err := getPrices(ctx, c)
	if err != nil {
		return out, err
	}
	found := map[string]*contract.Machine{}
	if connected(c) {
		s, err := open(ctx, c)
		if err != nil {
			return out, err
		}
		if err := fromAccount(ctx, s, list, found); err != nil {
			return out, err
		}
	} else {
		fromList(list, found)
	}
	for _, m := range found {
		if p.Location != "" {
			m.Offers = slices.DeleteFunc(m.Offers, func(o contract.Offer) bool { return o.Location != code(p.Location) })
		}
		if len(m.Offers) > 0 {
			out.Machines = append(out.Machines, *m)
		}
	}
	slices.SortFunc(out.Machines, func(a, b contract.Machine) int {
		if n := cost(a).Cmp(cost(b)); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// cost puts a machine without a price last.
func cost(m contract.Machine) *big.Rat {
	if h := m.Offers[0].Hourly; h != nil {
		if r, ok := new(big.Rat).SetString(h.Net); ok {
			return r
		}
	}
	return big.NewRat(1<<40, 1)
}

func machine(name string, vcpu, memory, disk int, p priced, known bool) *contract.Machine {
	cpu := "dedicated"
	if !known || p.shared {
		cpu = "shared"
	}
	return &contract.Machine{ID: name, Name: name, VCPU: vcpu, MemoryGb: float64(memory), Disk: contract.Disk{Gb: disk, Kind: "local"},
		CPU: cpu, Architecture: contract.X86, ManagedFirewall: true, Offers: []contract.Offer{}}
}

// fromAccount takes the machines from the regions themselves, because the
// price list does not cover the newer ones, and only the price from the list.
// A machine the list does not know has no price: zero would read as free.
func fromAccount(ctx context.Context, s *openstack.Session, list *prices, found map[string]*contract.Machine) error {
	regions := usable(s)
	flavors, err := module.Everywhere(ctx, regions, s.Flavors)
	if err != nil {
		return err
	}
	for i, r := range regions {
		for _, f := range flavors[i] {
			if !offered(f.Name) || list.graphics[f.Name] {
				continue
			}
			p, known := list.machines[f.Name]
			m := found[f.Name]
			if m == nil {
				// OVHcloud gives each GB of the machine's own name as 1000 MiB, not 1024.
				m = machine(f.Name, f.VCPUs, (f.RAM+500)/1000, f.DiskGb, p, known)
				found[f.Name] = m
			}
			offer(m, r, p)
		}
	}
	return nil
}

func fromList(list *prices, found map[string]*contract.Machine) {
	for _, name := range list.order {
		p := list.machines[name]
		if p.hourly == nil {
			continue
		}
		m := machine(name, p.vcpu, p.memory, p.disk, p, true)
		regions := p.regions
		if len(regions) == 0 {
			regions = listed
		}
		for _, r := range regions {
			offer(m, r, p)
		}
		found[name] = m
	}
}

// offer adds a location once. OVHcloud does not say whether there is room in
// it, so neither does this.
func offer(m *contract.Machine, region string, p priced) {
	where := code(region)
	if slices.ContainsFunc(m.Offers, func(o contract.Offer) bool { return o.Location == where }) {
		return
	}
	m.Offers = append(m.Offers, contract.Offer{Location: where, Hourly: p.hourly, Orderable: true})
}

func getOtherPrices(ctx context.Context, c *protocol.Connection, _ contract.PricesParams) (contract.PricesResult, error) {
	list, err := getPrices(ctx, c)
	if err != nil {
		return contract.PricesResult{}, err
	}
	return contract.PricesResult{VATRate: list.vat, VolumePerGbMonth: list.volume}, nil
}

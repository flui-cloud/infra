package azure

import (
	"cmp"
	"context"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// aMachine are the ones for everybody, of the generations Azure still sells to
// new customers, without a disk that is lost with the server.
var aMachine = regexp.MustCompile(`^Standard_(B\d+[a-z]*(_v2)?|[DE]\d+[a-ce-z]*_v[5-9]|F\d+[a-ce-z]*_v([6-9]|\d\d))$`)

const (
	least = 1.0
	most  = 64
)

// size is a machine in one region.
type size struct {
	name string
	// family is the kind of processor, as the limits of a subscription call it.
	family string
	vcpu   int
	memory float64
	arch   contract.Architecture
	disks  int
	// zones are the ones that have it, as numbers.
	zones []string
	// refused is why this subscription may not have it.
	refused string
}

func architecture(machine string) contract.Architecture {
	// A "p" after the number is how Azure marks an ARM processor.
	_, after, _ := strings.Cut(machine, "_")
	letters, _, _ := strings.Cut(strings.TrimLeft(after, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"), "_")
	if strings.Contains(letters, "p") {
		return contract.ARM
	}
	return contract.X86
}

var knownSizes module.Remembered[[]size]

func (a account) sizes(ctx context.Context, region string) ([]size, error) {
	return knownSizes.Get(a.who+region, time.Hour, func() ([]size, error) {
		select {
		case atOnce <- struct{}{}:
			defer func() { <-atOnce }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		all, err := listed(ctx, a.skus.NewListPager(&armcompute.ResourceSKUsClientListOptions{Filter: new("location eq '" + region + "'")}), func(p armcompute.ResourceSKUsClientListResponse) []*armcompute.ResourceSKU { return p.Value })
		if err != nil {
			return nil, err
		}
		may, err := a.allowed(ctx, region)
		out := []size{}
		for _, one := range all {
			if s, usable := sizeOf(one); usable {
				s.refused = cmp.Or(s.refused, s.never(may))
				out = append(out, s)
			}
		}
		return out, err
	})
}

func sizeOf(k *armcompute.ResourceSKU) (size, bool) {
	s := size{name: value(k.Name), family: strings.ToLower(value(k.Family)), disks: maxVolumes}
	if value(k.ResourceType) != "virtualMachines" || !aMachine.MatchString(s.name) {
		return s, false
	}
	can := map[string]string{}
	for _, c := range k.Capabilities {
		can[value(c.Name)] = value(c.Value)
	}
	s.vcpu, _ = strconv.Atoi(cmp.Or(can["vCPUsAvailable"], can["vCPUs"]))
	s.memory, _ = strconv.ParseFloat(can["MemoryGB"], 64)
	if n, err := strconv.Atoi(can["MaxDataDiskCount"]); err == nil {
		s.disks = n
	}
	if s.arch = contract.X86; strings.EqualFold(can["CpuArchitectureType"], "Arm64") {
		s.arch = contract.ARM
	}
	s.where(k)
	// The images need the second generation, and the volumes the older of the
	// two controllers.
	second := can["HyperVGenerations"] == "" || strings.Contains(can["HyperVGenerations"], "V2")
	scsi := can["DiskControllerTypes"] == "" || strings.Contains(can["DiskControllerTypes"], "SCSI")
	return s, s.vcpu > 0 && s.vcpu <= most && s.memory >= least && second && scsi
}

// where reads the zones that have a machine, and whether this subscription may
// have it.
func (s *size) where(k *armcompute.ResourceSKU) {
	for _, i := range k.LocationInfo {
		for _, z := range i.Zones {
			s.zones = append(s.zones, value(z))
		}
	}
	for _, r := range k.Restrictions {
		switch value(r.Type) {
		case armcompute.ResourceSKURestrictionsTypeLocation:
			s.refused = "Azure does not give this machine to this subscription here. A request to its support can change that."
		case armcompute.ResourceSKURestrictionsTypeZone:
			for _, z := range orNew(r.RestrictionInfo).Zones {
				s.zones = slices.DeleteFunc(s.zones, func(o string) bool { return o == value(z) })
			}
		}
	}
	slices.Sort(s.zones)
}

func (a account) machine(ctx context.Context, region, name string) (size, error) {
	all, err := a.sizes(ctx, region)
	if err != nil {
		return size{}, err
	}
	for _, s := range all {
		if s.name == name {
			return s, nil
		}
	}
	return size{}, protocol.Invalid("machine", "%s is not a machine this module offers in %s.", name, region)
}

// fits says whether a server like this can be made in a zone, or anywhere in
// the region when none is asked.
func (s size) fits(zone string, volumes int) error {
	switch {
	case s.refused != "":
		return protocol.Errorf(protocol.Capacity, "%s: %s", s.name, s.refused)
	case zone != "" && !slices.Contains(s.zones, zone):
		return protocol.Invalid("zone", "%s is not offered in zone %s. It is in %s.", s.name, zone, cmp.Or(strings.Join(s.zones, ", "), "none"))
	case volumes > s.disks:
		return protocol.Invalid("volumes", "%s can have at most %d volumes.", s.name, s.disks)
	}
	return nil
}

func (s size) describe() *contract.Machine {
	m := &contract.Machine{ID: s.name, Name: strings.ReplaceAll(strings.TrimPrefix(s.name, "Standard_"), "_", " "), VCPU: s.vcpu, MemoryGb: s.memory, Disk: contract.Disk{Gb: smallest, SmallestGb: smallest, Kind: "network"},
		CPU: "dedicated", Architecture: s.arch, ManagedFirewall: true, Offers: []contract.Offer{}}
	if strings.HasPrefix(s.name, "Standard_B") {
		m.CPU = "shared"
	}
	return m
}

func (s size) offer(region string, prices *priceList) contract.Offer {
	out := contract.Offer{Location: region, Hourly: prices.money(s.name), Orderable: s.refused == "", Reason: s.refused}
	for _, z := range s.zones {
		out.Zones = append(out.Zones, region+"-"+z)
	}
	return out
}

// asked are the regions to look in, and the only zone that counts if one was
// named.
func (a account) asked(ctx context.Context, place string) ([]string, string, error) {
	if place != "" {
		r, zone, err := a.resolve(ctx, "location", place)
		return []string{r.name}, zone, err
	}
	all, err := a.opened(ctx)
	out := []string{}
	for _, r := range all {
		out = append(out, r.name)
	}
	return out, "", err
}

func machines(ctx context.Context, c *protocol.Connection, p contract.MachinesParams) (contract.MachinesResult, error) {
	out := contract.MachinesResult{Machines: []contract.Machine{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	regions, zone, err := a.asked(ctx, p.Location)
	if err != nil {
		return out, err
	}
	var here [][]size
	var prices []*priceList
	err = module.Together(ctx, func(ctx context.Context) (err error) {
		here, err = module.Everywhere(ctx, regions, a.sizes)
		return err
	}, func(ctx context.Context) (err error) {
		prices, err = module.Everywhere(ctx, regions, a.pricesIn)
		return err
	})
	if err != nil {
		return out, err
	}
	byName := map[string]*contract.Machine{}
	for i, region := range regions {
		for _, s := range here[i] {
			if zone != "" && !slices.Contains(s.zones, zone) {
				continue
			}
			m := byName[s.name]
			if m == nil {
				m = s.describe()
				byName[s.name] = m
			}
			m.Offers = append(m.Offers, s.offer(region, prices[i]))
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

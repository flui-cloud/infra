package oracle

import (
	"cmp"
	"context"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// family is a kind of machine that takes any number of cores and any memory.
// Oracle sells whole cores: a core of Intel or AMD is two processors.
type family struct {
	shape, cpu string
	perCore    int
	arch       contract.Architecture
	core, ram  string
}

var families = []family{
	{"VM.Standard.A1.Flex", "Ampere Altra", 1, contract.ARM, "B93297", "B93298"},
	{"VM.Standard.A2.Flex", "AmpereOne", 2, contract.ARM, "B109529", "B109530"},
	{"VM.Standard.E4.Flex", "AMD EPYC, third generation", 2, contract.X86, "B93113", "B93114"},
	{"VM.Standard.E5.Flex", "AMD EPYC, fourth generation", 2, contract.X86, "B97384", "B97385"},
	{"VM.Standard.E6.Flex", "AMD EPYC, fifth generation", 2, contract.X86, "B111129", "B111130"},
	{"VM.Standard3.Flex", "Intel Xeon, third generation", 2, contract.X86, "B94176", "B94177"},
}

// free is the family Oracle gives some of every month, to every account.
const free = "VM.Standard.A1.Flex"

// profile is one machine of a family, as Flui offers it: Oracle itself has no
// sizes to choose from.
type profile struct {
	family
	vcpu, memory int
}

func (p profile) id() string {
	return p.shape + "-" + strconv.Itoa(p.vcpu) + "-" + strconv.Itoa(p.memory)
}

func (p profile) cores() int { return p.vcpu / p.perCore }

func profiles() []profile {
	out := []profile{}
	for _, f := range families {
		for _, vcpu := range []int{2, 4, 8, 16} {
			for _, each := range []int{2, 4, 8} {
				out = append(out, profile{f, vcpu, vcpu * each})
			}
		}
		if f.shape == free {
			// All of what is free, in one machine and in two.
			out = append(out, profile{f, 1, 6}, profile{f, 2, 12})
		}
	}
	return out
}

var aSize = regexp.MustCompile(`^(.+)-(\d{1,3})-(\d{1,4})$`)

// sized reads a machine by its id, also one that Flui does not list.
func sized(id string) (profile, error) {
	wrong := protocol.Invalid("machine", "%q is not a machine of Oracle Cloud this module knows.", id)
	m := aSize.FindStringSubmatch(id)
	if m == nil {
		return profile{}, wrong
	}
	at := slices.IndexFunc(families, func(f family) bool { return f.shape == m[1] })
	if at < 0 {
		return profile{}, wrong
	}
	p := profile{family: families[at]}
	p.vcpu, _ = strconv.Atoi(m[2])
	p.memory, _ = strconv.Atoi(m[3])
	if p.vcpu == 0 || p.vcpu%p.perCore != 0 || p.memory < p.cores() || p.memory > 64*p.cores() {
		return profile{}, protocol.Invalid("machine", "%s cannot be made: this family has %d vCPU for each core, with 1 to 64 GB each.", id, p.perCore)
	}
	return p, nil
}

// machineOf is the id of the machine a server is.
func machineOf(i core.Instance) string {
	if i.ShapeConfig == nil {
		return value(i.Shape)
	}
	return named(value(i.Shape), value(i.ShapeConfig.Ocpus), value(i.ShapeConfig.MemoryInGBs))
}

func named(shape string, cores, memory float32) string {
	at := slices.IndexFunc(families, func(f family) bool { return f.shape == shape })
	if at < 0 {
		return shape
	}
	return profile{families[at], int(cores) * families[at].perCore, int(memory)}.id()
}

func architecture(shape string) contract.Architecture {
	if strings.Contains(shape, ".A1.") || strings.Contains(shape, ".A2.") || strings.Contains(shape, ".A4.") {
		return contract.ARM
	}
	return contract.X86
}

var knownShapes module.Remembered[[]string]

// offering are the zones of a region where a machine can be had.
func (r region) offering(ctx context.Context, a account, has opened, machine string) ([]string, error) {
	m, err := sized(machine)
	if err != nil {
		return nil, err
	}
	all, err := a.offers(ctx, has)
	if err == nil && len(all[m.shape]) == 0 {
		err = protocol.Invalid("machine", "%s is not offered in %s to this account.", machine, r.name)
	}
	return all[m.shape], err
}

// offers are, by family, the zones that have it.
func (a account) offers(ctx context.Context, has opened) (map[string][]string, error) {
	r, err := a.in(has.name)
	if err != nil {
		return nil, err
	}
	zones := has.zoneIDs()
	found, err := module.Everywhere(ctx, zones, func(ctx context.Context, zone string) ([]string, error) {
		return knownShapes.Get(a.who+zone, time.Hour, func() ([]string, error) {
			all, err := r.shapes(ctx, has.zones[zone])
			names := []string{}
			for _, s := range all {
				names = append(names, value(s.Shape))
			}
			return names, err
		})
	})
	out := map[string][]string{}
	for i, zone := range zones {
		for _, f := range families {
			if slices.Contains(found[i], f.shape) {
				out[f.shape] = append(out[f.shape], zone)
			}
		}
	}
	return out, err
}

// asked are the regions to look in, and the only zone that counts if one was
// named.
func (a account) asked(ctx context.Context, place string) ([]opened, string, error) {
	if place == "" {
		all, err := a.opened(ctx)
		return all, "", err
	}
	_, has, zone, err := a.resolve(ctx, "location", place)
	return []opened{has}, zone, err
}

func machines(ctx context.Context, c *protocol.Connection, p contract.MachinesParams) (contract.MachinesResult, error) {
	out := contract.MachinesResult{Machines: []contract.Machine{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	regions, only, err := a.asked(ctx, p.Location)
	if err != nil {
		return out, err
	}
	prices := a.prices(ctx)
	byName := map[string]*contract.Machine{}
	for _, has := range regions {
		found, err := a.offered(ctx, has, only, p.Live, prices)
		if err != nil {
			return out, err
		}
		for _, one := range profiles() {
			offer, there := found[one.id()]
			if !there {
				continue
			}
			if byName[one.id()] == nil {
				byName[one.id()] = describe(one)
			}
			byName[one.id()].Offers = append(byName[one.id()].Offers, offer)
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

// offered are the machines of a region, by id.
func (a account) offered(ctx context.Context, has opened, only string, live bool, prices priceList) (map[string]contract.Offer, error) {
	here, err := a.offers(ctx, has)
	if err != nil {
		return nil, err
	}
	var room map[string]bool
	known := false
	if live {
		if room, known, err = a.room(ctx, has, only); err != nil {
			return nil, err
		}
	}
	out := map[string]contract.Offer{}
	for _, one := range profiles() {
		zones := slices.DeleteFunc(slices.Clone(here[one.shape]), func(z string) bool { return only != "" && z != only })
		if len(zones) == 0 {
			continue
		}
		offer := contract.Offer{Location: has.name, Zones: zones, Hourly: prices.machine(one), Orderable: true}
		if known {
			offer.Available = new(room[one.id()])
		}
		out[one.id()] = offer
	}
	return out, nil
}

func describe(p profile) *contract.Machine {
	m := &contract.Machine{ID: p.id(), Name: strings.TrimSuffix(strings.TrimPrefix(p.shape, "VM."), ".Flex") + " " + strconv.Itoa(p.vcpu) + " vCPU " + strconv.Itoa(p.memory) + " GB",
		Description: p.cpu, VCPU: p.vcpu, MemoryGb: float64(p.memory), Disk: contract.Disk{Gb: smallest, SmallestGb: smallest, Kind: "network"},
		CPU: "dedicated", Architecture: p.arch, ManagedFirewall: true, Offers: []contract.Offer{}}
	if p.shape == free {
		m.Description += ". Every account has some hours of this machine free each month, in its home region. The price is for what comes after"
	}
	return m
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

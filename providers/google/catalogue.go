package google

import (
	"cmp"
	"context"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// general are the machines for everybody. The rest is for graphics, storage or
// very large databases, or comes with disks that are lost with the server.
const general = `(e2|n2|n2d|n4|n4a|n4d|t2a|t2d|c3|c3d|c4|c4a|c4d)-(micro|small|medium|standard|highcpu|highmem)(-[0-9]+)?`

var aMachine = regexp.MustCompile(`^` + general + `$`)

const leastMb = 1024

type offered struct {
	types map[string]*compute.MachineType
	zones map[string][]string
}

var (
	knownTypes module.Remembered[[]*compute.MachineType]
	// atOnce keeps Google from asking to slow down.
	atOnce = make(chan struct{}, 16)
)

func (a account) typesOf(ctx context.Context, zone string) ([]*compute.MachineType, error) {
	return knownTypes.Get(a.who+zone, time.Hour, func() ([]*compute.MachineType, error) {
		select {
		case atOnce <- struct{}{}:
			defer func() { <-atOnce }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		out := []*compute.MachineType{}
		err := a.MachineTypes.List(a.project, zone).Filter(`name eq "`+general+`"`).MaxResults(pageSize).Pages(ctx, func(p *compute.MachineTypeList) error {
			for _, t := range p.Items {
				if aMachine.MatchString(t.Name) && t.MemoryMb >= leastMb && t.Deprecated == nil {
					out = append(out, t)
				}
			}
			return nil
		})
		return out, said(err)
	})
}

// typesIn are the machines of a region or of one of its zones.
func (a account) typesIn(ctx context.Context, place string) (offered, error) {
	out := offered{types: map[string]*compute.MachineType{}, zones: map[string][]string{}}
	r, zone, err := a.resolve(ctx, "location", place)
	if err != nil {
		return out, err
	}
	zones := r.zones
	if zone != "" {
		zones = []string{zone}
	}
	all, err := module.Everywhere(ctx, zones, a.typesOf)
	for i, zone := range zones {
		for _, t := range all[i] {
			out.types[t.Name] = t
			out.zones[t.Name] = append(out.zones[t.Name], zone)
		}
	}
	return out, err
}

func machines(ctx context.Context, c *protocol.Connection, p contract.MachinesParams) (contract.MachinesResult, error) {
	out := contract.MachinesResult{Machines: []contract.Machine{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	places := []string{p.Location}
	if p.Location == "" {
		places = nil
		all, err := a.regions(ctx)
		if err != nil {
			return out, err
		}
		for _, r := range all {
			places = append(places, r.name)
		}
	}
	var prices *priceList
	var here []offered
	err = module.Together(ctx, func(ctx context.Context) (err error) {
		prices, err = a.prices(ctx)
		return err
	}, func(ctx context.Context) (err error) {
		here, err = module.Everywhere(ctx, places, a.typesIn)
		return err
	})
	if err != nil {
		return out, err
	}
	byName := map[string]*contract.Machine{}
	for i, place := range places {
		for name, t := range here[i].types {
			if byName[name] == nil {
				byName[name] = describe(t)
			}
			byName[name].Offers = append(byName[name].Offers, contract.Offer{Location: regionOf(place), Zones: here[i].zones[name], Hourly: prices.machine(t, regionOf(place)), Orderable: true})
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

func describe(t *compute.MachineType) *contract.Machine {
	m := &contract.Machine{ID: t.Name, Name: t.Name, VCPU: int(t.GuestCpus), MemoryGb: float64(t.MemoryMb) / 1024, Disk: contract.Disk{Gb: defaultDisk, Kind: "network"},
		CPU: "dedicated", Architecture: architecture(t.Name), ManagedFirewall: true, Offers: []contract.Offer{}}
	if t.IsSharedCpu {
		m.CPU = "shared"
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

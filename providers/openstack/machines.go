package openstack

import (
	"cmp"
	"context"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
)

const (
	// smallestDisk is the least a node works with, and usualDisk what it gets
	// when nobody says.
	smallestDisk = 20
	usualDisk    = 40
)

var (
	// unusableName is for the clouds that say nothing else about a machine type.
	unusableName = regexp.MustCompile(`(?i)(^|[^a-z0-9])(v?gpu|cuda|nvidia|win|windows|baremetal|bare-metal|metal|arm64|aarch64|arm|ironic)([^a-z]|$)`)
	// cards are names of graphics cards, which some clouds use for the machine.
	cards    = regexp.MustCompile(`(?i)(^|[^a-z0-9])(a10|a16|a30|a40|a100|b200|b300|h100|h200|l4|l40s?|p100|v100|rtx\d*|mi\d{3}x?)([^a-z0-9]|$)`)
	otherCPU = regexp.MustCompile(`(?i)^(aarch64|arm|ppc|s390|mips|riscv)`)
)

// offered leaves out the machine types Flui cannot use: with a graphics card,
// for Windows, whole computers, and other processors.
func offered(f cloud.Flavor) bool {
	if f.VCPUs < 1 || unusableName.MatchString(f.Name) || cards.MatchString(f.Name) {
		return false
	}
	for key, v := range f.ExtraSpecs {
		switch {
		case key == "pci_passthrough:alias", strings.HasPrefix(key, "resources:VGPU"), strings.HasPrefix(key, "resources:CUSTOM_"),
			strings.HasPrefix(key, "trait:HW_CPU_AARCH64"), strings.Contains(key, "arch") && otherCPU.MatchString(strings.TrimPrefix(v, "s== ")):
			return false
		}
	}
	return true
}

// onVolume is the size of the volume a server starts from, or zero where the
// disk of the machine type is enough.
func onVolume(f cloud.Flavor, asked, image int) int {
	if f.Disk >= max(smallestDisk, asked, image) {
		return 0
	}
	if asked == 0 {
		asked = usualDisk
	}
	return max(asked, smallestDisk, image)
}

func toMachine(f cloud.Flavor) contract.Machine {
	m := contract.Machine{ID: f.Name, Name: f.Name, Description: f.Description, VCPU: f.VCPUs, MemoryGb: math.Round(float64(f.RAM)/102.4) / 10,
		Disk: contract.Disk{Gb: f.Disk, Kind: "local"}, CPU: "shared", Architecture: contract.X86, Offers: []contract.Offer{}}
	if f.ExtraSpecs["hw:cpu_policy"] == "dedicated" {
		m.CPU = "dedicated"
	}
	if size := onVolume(f, 0, 0); size > 0 {
		m.Disk = contract.Disk{Gb: size, SmallestGb: smallestDisk, Kind: "network"}
	}
	return m
}

func machines(ctx context.Context, c *protocol.Connection, p contract.MachinesParams) (contract.MachinesResult, error) {
	out := contract.MachinesResult{Machines: []contract.Machine{}}
	a, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	regions := a.usable()
	if p.Location != "" {
		region, err := a.resolve(p.Location)
		if err != nil {
			return out, err
		}
		regions = []string{region}
	}
	found, err := module.Everywhere(ctx, regions, a.FlavorsInFull)
	if err != nil {
		return out, err
	}
	for i, region := range regions {
		for _, f := range found[i] {
			if m := toMachine(f); offered(f) && (m.Disk.Kind != "network" || a.disks(region)) {
				out.Machines = offer(out.Machines, m, region)
			}
		}
	}
	slices.SortFunc(out.Machines, func(a, b contract.Machine) int {
		return cmp.Or(cmp.Compare(a.VCPU, b.VCPU), cmp.Compare(a.MemoryGb, b.MemoryGb), strings.Compare(a.ID, b.ID))
	})
	return out, nil
}

// offer adds a machine of a region. A name can be another machine in another
// region, and then it is offered only where it is the first one.
func offer(all []contract.Machine, m contract.Machine, region string) []contract.Machine {
	n := slices.IndexFunc(all, func(had contract.Machine) bool { return had.ID == m.ID })
	if n < 0 {
		n = len(all)
		all = append(all, m)
	} else if had := all[n]; had.VCPU != m.VCPU || had.MemoryGb != m.MemoryGb || had.Disk != m.Disk {
		return all
	}
	all[n].Offers = append(all[n].Offers, contract.Offer{Location: region, Orderable: true})
	return all
}

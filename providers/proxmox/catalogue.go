package proxmox

import (
	"context"
	"fmt"
	"regexp"
	"strconv"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

const (
	usualDisk = 40
	// smallest is what the image itself takes.
	smallest = 4
	gigabyte = 1 << 30
)

// profile is a size of server. Proxmox has none: any number of processors and
// any memory will do, so these are only the ones worth showing.
type profile struct{ cpus, memory int }

var profiles = []profile{{1, 2}, {2, 2}, {2, 4}, {2, 8}, {4, 8}, {4, 16}, {8, 16}, {8, 32}, {16, 32}, {16, 64}}

var profileName = regexp.MustCompile(`^([1-9]\d{0,2})c-([1-9]\d{0,3})g$`)

func (p profile) id() string { return fmt.Sprintf("%dc-%dg", p.cpus, p.memory) }

func profileOf(id string) (profile, error) {
	found := profileName.FindStringSubmatch(id)
	if found == nil {
		return profile{}, protocol.Invalid("machine", "A size of server is written like 2c-4g, for 2 processors and 4 GB of memory.")
	}
	cpus, _ := strconv.Atoi(found[1])
	memory, _ := strconv.Atoi(found[2])
	return profile{cpus, memory}, nil
}

// machineOf is the size of a server that is there.
func machineOf(c config) string {
	cpus := max(c["cores"].number(), 1) * max(c["sockets"].number(), 1)
	memory, with := parts(c["memory"])
	if memory == "" {
		memory = with["current"]
	}
	mb := plain(memory).number()
	if mb%1024 != 0 {
		return fmt.Sprintf("%dc-%dm", cpus, mb)
	}
	return profile{int(cpus), int(mb / 1024)}.id()
}

// fits says why a computer cannot have a server of this size at all.
func (p profile) fits(n thing) string {
	switch {
	case n.Arch != "" && n.Arch != "x86_64":
		return "This computer has an ARM processor, which this module cannot use yet."
	case int64(p.cpus) > n.CPUs.number():
		return fmt.Sprintf("%s has %d processors.", n.Node, n.CPUs.number())
	case int64(p.memory)*gigabyte > n.Memory.number():
		return fmt.Sprintf("%s has %d GB of memory.", n.Node, n.Memory.number()/gigabyte)
	}
	return ""
}

func (n thing) free() int64 { return max(n.Memory.number()-n.Used.number(), 0) }

func machines(ctx context.Context, c *protocol.Connection, p contract.MachinesParams) (contract.MachinesResult, error) {
	out := contract.MachinesResult{Machines: []contract.Machine{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	nodes, err := a.nodes(ctx)
	if err != nil {
		return out, err
	}
	for _, one := range profiles {
		m := contract.Machine{ID: one.id(), Name: fmt.Sprintf("%d vCPU, %d GB", one.cpus, one.memory), VCPU: one.cpus, MemoryGb: float64(one.memory),
			Disk: contract.Disk{Gb: usualDisk, Kind: "local"}, CPU: "shared", Architecture: contract.X86, Offers: []contract.Offer{}}
		some := false
		for _, n := range nodes {
			if p.Location != "" && n.Node != p.Location {
				continue
			}
			why := one.fits(n)
			some = some || why == ""
			m.Offers = append(m.Offers, contract.Offer{Location: n.Node, Zones: []string{n.Node}, Orderable: why == "", Reason: why,
				Available: new(why == "" && n.Status == "online" && n.free() >= int64(one.memory)*gigabyte)})
		}
		if some {
			out.Machines = append(out.Machines, m)
		}
	}
	return out, nil
}

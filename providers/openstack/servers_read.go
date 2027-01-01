package openstack

import (
	"context"
	"net/netip"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
)

var statuses = map[string]contract.ServerStatus{
	"ACTIVE": contract.ServerRunning, "RESCUE": contract.ServerRunning, "PASSWORD": contract.ServerRunning, "MIGRATING": contract.ServerRunning,
	"BUILD": contract.ServerCreating, "REBOOT": contract.ServerStarting, "HARD_REBOOT": contract.ServerStarting,
	"SHUTOFF": contract.ServerStopped, "PAUSED": contract.ServerStopped, "SUSPENDED": contract.ServerStopped,
	"SHELVED": contract.ServerStopped, "SHELVED_OFFLOADED": contract.ServerStopped,
	"RESIZE": contract.ServerRebuilding, "VERIFY_RESIZE": contract.ServerRebuilding, "REVERT_RESIZE": contract.ServerRebuilding, "REBUILD": contract.ServerRebuilding,
	"DELETED": contract.ServerDeleting, aside: contract.ServerDeleting, "ERROR": contract.ServerFailed,
}

func status(o cloud.Server) contract.ServerStatus {
	switch o.TaskState {
	case "deleting":
		return contract.ServerDeleting
	case "powering-off":
		return contract.ServerStopping
	case "powering-on":
		return contract.ServerStarting
	}
	if s, ok := statuses[o.Status]; ok {
		return s
	}
	return contract.ServerUnknown
}

// around is what a server is made of and does not say itself. The addresses
// come from the network service: the compute service lists them by the name of
// the network, which two networks can share.
type around struct {
	flavors   map[string]string
	networks  map[string]cloud.NetworkInfo
	ports     []cloud.GuardedPort
	addresses map[string]string
	// roots are the volumes servers start from, which are not theirs to keep.
	roots map[string]bool
}

func (a *account) surroundings(ctx context.Context, region string, servers []cloud.Server) (around, error) {
	out := around{flavors: map[string]string{}, networks: map[string]cloud.NetworkInfo{}, addresses: map[string]string{}, roots: map[string]bool{}}
	if len(servers) == 0 {
		return out, nil
	}
	one := ""
	if len(servers) == 1 {
		one = servers[0].ID
	}
	var flavors []cloud.Flavor
	var networks []cloud.NetworkInfo
	var addresses []cloud.Address
	var volumes []cloud.Volume
	reads := []func(ctx context.Context) error{
		module.Into(&networks, func(ctx context.Context) ([]cloud.NetworkInfo, error) { return a.Networks(ctx, region) }),
		module.Into(&out.ports, func(ctx context.Context) ([]cloud.GuardedPort, error) { return a.PortsOf(ctx, region, one) }),
		module.Into(&addresses, func(ctx context.Context) ([]cloud.Address, error) { return orNone(a.Addresses)(ctx, region) }),
	}
	if slices.ContainsFunc(servers, func(o cloud.Server) bool { return o.Machine.Name == "" }) {
		reads = append(reads, module.Into(&flavors, func(ctx context.Context) ([]cloud.Flavor, error) { return a.Flavors(ctx, region) }))
	}
	// A server that starts from a volume has no image of its own.
	if a.disks(region) && slices.ContainsFunc(servers, func(o cloud.Server) bool { return len(o.Image) == 0 }) {
		reads = append(reads, module.Into(&volumes, func(ctx context.Context) ([]cloud.Volume, error) { return a.Volumes(ctx, region) }))
	}
	err := module.Together(ctx, reads...)
	for _, f := range flavors {
		out.flavors[f.ID] = f.Name
	}
	for _, n := range networks {
		out.networks[n.ID] = n
	}
	for _, one := range addresses {
		if one.PortID != "" {
			out.addresses[one.PortID] = one.FloatingIP
		}
	}
	for _, v := range volumes {
		out.roots[v.ID] = isRoot(v)
	}
	return out, err
}

func (a *account) toServer(o cloud.Server, region string, with around) contract.Server {
	machine := o.Machine.Name
	if machine == "" {
		machine = with.flavors[o.Machine.ID]
	}
	out := contract.Server{Ref: contract.Ref{ID: o.ID, Location: region}, Name: o.Name, Machine: machine, Zone: o.AvailabilityZone,
		Architecture: contract.X86, Status: status(o), ProviderStatus: o.Status, StatusReason: o.Fault.Message, Rescue: o.Status == "RESCUE",
		Addresses: a.addressesIn(o.ID, with), Labels: labels(o.Metadata), InitialUser: initialUser, CreatedAt: cloud.When(o.Created), Volumes: []contract.AttachedVolume{}}
	for _, v := range o.AttachedVolumes {
		if !with.roots[v.ID] {
			out.Volumes = append(out.Volumes, contract.AttachedVolume{Ref: contract.Ref{ID: v.ID, Location: region}})
		}
	}
	return out
}

// addressesIn tells public from private by where an address comes from. In the
// cloud of a company the public ones can look private.
func (a *account) addressesIn(server string, with around) contract.Addresses {
	out := contract.Addresses{Public4Survives: true, Private: []contract.PrivateAddress{}}
	card := ""
	for _, p := range with.ports {
		if p.DeviceID != server {
			continue
		}
		if given := with.addresses[p.ID]; given != "" {
			out.Public4 = given
		}
		n := with.networks[p.NetworkID]
		outer := a.outer(n)
		for _, at := range p.FixedIPs {
			ip, err := netip.ParseAddr(at.IPAddress)
			switch {
			case err != nil:
			case outer && ip.Is4():
				card = at.IPAddress
			case outer && ip.IsGlobalUnicast() && !ip.IsPrivate():
				out.Public6 = at.IPAddress
			case !outer && !n.Shared && ip.Is4():
				out.Private = append(out.Private, contract.PrivateAddress{Network: p.NetworkID, IP: at.IPAddress})
			}
		}
	}
	if out.Public4 == "" {
		out.Public4 = card
	}
	slices.SortFunc(out.Private, func(a, b contract.PrivateAddress) int { return strings.Compare(a.IP, b.IP) })
	return out
}

func (a *account) outer(n cloud.NetworkInfo) bool {
	return n.External || a.publicNetwork != "" && (n.ID == a.publicNetwork || n.Name == a.publicNetwork)
}

// describe is one server in full, with where its volumes appear.
func (a *account) describe(ctx context.Context, region string, o cloud.Server) (contract.Server, error) {
	with, err := a.surroundings(ctx, region, []cloud.Server{o})
	if err != nil {
		return contract.Server{}, err
	}
	out := a.toServer(o, region, with)
	there, err := a.Attachments(ctx, region, o.ID)
	if err != nil {
		return out, err
	}
	out.Volumes = out.Volumes[:0]
	for _, v := range there {
		if !with.roots[v.VolumeID] {
			out.Volumes = append(out.Volumes, contract.AttachedVolume{Ref: contract.Ref{ID: v.VolumeID, Location: region}, Device: v.Device})
		}
	}
	return out, nil
}

func listServers(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.ServersResult, error) {
	out := contract.ServersResult{Servers: []contract.Server{}}
	a, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	found, err := module.Everywhere(ctx, a.usable(), func(ctx context.Context, region string) ([]contract.Server, error) {
		all, err := a.Servers(ctx, region)
		if err != nil {
			return nil, err
		}
		all = slices.DeleteFunc(all, func(o cloud.Server) bool { return !module.Has(o.Metadata, p.Labels) })
		with, err := a.surroundings(ctx, region, all)
		if err != nil {
			return nil, err
		}
		list := make([]contract.Server, 0, len(all))
		for _, o := range all {
			list = append(list, a.toServer(o, region, with))
		}
		return list, nil
	})
	if err != nil {
		return out, err
	}
	out.Servers = append(out.Servers, slices.Concat(found...)...)
	return out, nil
}

func getServer(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Server, error) {
	a, err := open(ctx, c)
	if err != nil {
		return contract.Server{}, err
	}
	o, region, err := a.whereIsServer(ctx, p.Ref)
	if err != nil {
		return contract.Server{}, err
	}
	if region == "" {
		return contract.Server{}, missing("server")
	}
	return a.describe(ctx, region, o)
}

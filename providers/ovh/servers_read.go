package ovh

import (
	"context"
	"net/netip"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
)

func public4(o openstack.Server) string {
	for _, list := range o.Networks {
		for _, a := range list {
			if ip, err := netip.ParseAddr(a.Address); err == nil && ip.Is4() && !ip.IsPrivate() {
				return a.Address
			}
		}
	}
	return ""
}

var statuses = map[string]contract.ServerStatus{
	"ACTIVE": contract.ServerRunning, "RESCUE": contract.ServerRunning, "PASSWORD": contract.ServerRunning, "MIGRATING": contract.ServerRunning,
	"BUILD": contract.ServerCreating, "REBOOT": contract.ServerStarting, "HARD_REBOOT": contract.ServerStarting,
	"SHUTOFF": contract.ServerStopped, "PAUSED": contract.ServerStopped, "SUSPENDED": contract.ServerStopped,
	"SHELVED": contract.ServerStopped, "SHELVED_OFFLOADED": contract.ServerStopped,
	"RESIZE": contract.ServerRebuilding, "VERIFY_RESIZE": contract.ServerRebuilding, "REVERT_RESIZE": contract.ServerRebuilding, "REBUILD": contract.ServerRebuilding,
	"DELETED": contract.ServerDeleting, "SOFT_DELETED": contract.ServerDeleting, "ERROR": contract.ServerFailed,
}

func status(o openstack.Server) contract.ServerStatus {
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

// toServer describes a server. flavors and networks turn the ids and names
// OpenStack gives into the ones Flui uses.
func toServer(o openstack.Server, region string, flavors, networks map[string]string) contract.Server {
	machine := o.Machine.Name
	if machine == "" {
		machine = flavors[o.Machine.ID]
	}
	out := contract.Server{Ref: contract.Ref{ID: o.ID, Location: region}, Name: o.Name, Machine: machine, Zone: zoneOf(o.AvailabilityZone),
		Architecture: contract.X86, Status: status(o), ProviderStatus: o.Status, StatusReason: o.Fault.Message, Rescue: o.Status == "RESCUE",
		Addresses: contract.Addresses{Public4: public4(o), Public4Survives: true, Private: []contract.PrivateAddress{}},
		Labels:    labels(o.Metadata), InitialUser: "ubuntu", CreatedAt: openstack.When(o.Created), Volumes: []contract.AttachedVolume{}}
	for name, list := range o.Networks {
		for _, a := range list {
			ip, err := netip.ParseAddr(a.Address)
			switch {
			case err != nil:
			case ip.IsPrivate() && ip.Is4():
				out.Addresses.Private = append(out.Addresses.Private, contract.PrivateAddress{Network: networks[name], IP: a.Address})
			case ip.Is6() && ip.IsGlobalUnicast() && !ip.IsPrivate():
				out.Addresses.Public6 = a.Address
			}
		}
	}
	slices.SortFunc(out.Addresses.Private, func(a, b contract.PrivateAddress) int { return strings.Compare(a.IP, b.IP) })
	for _, v := range o.AttachedVolumes {
		out.Volumes = append(out.Volumes, contract.AttachedVolume{Ref: contract.Ref{ID: v.ID, Location: region}})
	}
	return out
}

// names reads what toServer needs to know about a region.
func names(ctx context.Context, s *openstack.Session, region string, servers []openstack.Server) (flavors, networks map[string]string, err error) {
	flavors, networks = map[string]string{}, map[string]string{}
	unnamed := slices.ContainsFunc(servers, func(o openstack.Server) bool { return o.Machine.Name == "" })
	joined := slices.ContainsFunc(servers, func(o openstack.Server) bool { return len(o.Networks) > 1 })
	if unnamed {
		all, err := s.Flavors(ctx, region)
		if err != nil {
			return nil, nil, err
		}
		for _, f := range all {
			flavors[f.ID] = f.Name
		}
	}
	if joined {
		all, err := s.Networks(ctx, region)
		if err != nil {
			return nil, nil, err
		}
		for _, n := range all {
			networks[n.Name] = n.ID
		}
	}
	return flavors, networks, nil
}

// describe is one server in full, with where its volumes appear.
func describe(ctx context.Context, s *openstack.Session, region string, o openstack.Server) (contract.Server, error) {
	flavors, networks, err := names(ctx, s, region, []openstack.Server{o})
	if err != nil {
		return contract.Server{}, err
	}
	out := toServer(o, region, flavors, networks)
	there, err := s.Attachments(ctx, region, o.ID)
	if err != nil {
		return out, err
	}
	out.Volumes = out.Volumes[:0]
	for _, a := range there {
		out.Volumes = append(out.Volumes, contract.AttachedVolume{Ref: contract.Ref{ID: a.VolumeID, Location: region}, Device: a.Device})
	}
	return out, nil
}

func listServers(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.ServersResult, error) {
	out := contract.ServersResult{Servers: []contract.Server{}}
	s, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	found, err := module.Everywhere(ctx, s.Regions(openstack.Compute), func(ctx context.Context, region string) ([]contract.Server, error) {
		all, err := s.Servers(ctx, region)
		if err != nil {
			return nil, err
		}
		all = slices.DeleteFunc(all, func(o openstack.Server) bool { return !module.Has(o.Metadata, p.Labels) })
		flavors, networks, err := names(ctx, s, region, all)
		if err != nil {
			return nil, err
		}
		list := make([]contract.Server, 0, len(all))
		for _, o := range all {
			list = append(list, toServer(o, region, flavors, networks))
		}
		return list, nil
	})
	if err != nil {
		return out, err
	}
	out.Servers = append(out.Servers, slices.Concat(found...)...)
	return out, nil
}

func whereIsServer(ctx context.Context, s *openstack.Session, ref contract.Ref) (openstack.Server, string, error) {
	region, id := module.Split(ref)
	return module.Locate(ctx, module.Search(s.Regions(openstack.Compute), region), func(ctx context.Context, region string) (openstack.Server, error) {
		return s.Server(ctx, region, id)
	})
}

func getServer(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Server, error) {
	s, err := open(ctx, c)
	if err != nil {
		return contract.Server{}, err
	}
	o, region, err := whereIsServer(ctx, s, p.Ref)
	if err != nil {
		return contract.Server{}, err
	}
	if region == "" {
		return contract.Server{}, missing("server")
	}
	return describe(ctx, s, region, o)
}

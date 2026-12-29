package hetzner

import (
	"context"
	"net/netip"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

const initialUser = "root"

var statuses = map[hcloud.ServerStatus]contract.ServerStatus{
	hcloud.ServerStatusInitializing: contract.ServerCreating, hcloud.ServerStatusStarting: contract.ServerStarting,
	hcloud.ServerStatusRunning: contract.ServerRunning, hcloud.ServerStatusStopping: contract.ServerStopping,
	hcloud.ServerStatusOff: contract.ServerStopped, hcloud.ServerStatusDeleting: contract.ServerDeleting,
	hcloud.ServerStatusRebuilding: contract.ServerRebuilding, hcloud.ServerStatusMigrating: contract.ServerRebuilding,
}

func said(s *hcloud.Server, volumes []volume) contract.Server {
	out := contract.Server{Ref: contract.Ref{ID: id(s.ID), Location: place(s.Location)}, Name: s.Name, Zone: place(s.Location),
		Status: statuses[s.Status], ProviderStatus: string(s.Status), Rescue: s.RescueEnabled,
		Addresses: contract.Addresses{Public4: address(s.PublicNet.IPv4.IP), Public4Survives: true, Private: []contract.PrivateAddress{}},
		Labels:    labels(s.Labels), InitialUser: initialUser, CreatedAt: moment(s.Created), Volumes: []contract.AttachedVolume{}}
	if out.Status == "" {
		out.Status = contract.ServerUnknown
	}
	if t := s.ServerType; t != nil {
		out.Machine, out.Architecture = t.Name, contract.Architecture(t.Architecture)
	}
	// Hetzner gives a server a whole network and sets up its first address.
	if first, ok := netip.AddrFromSlice(s.PublicNet.IPv6.IP); ok {
		out.Addresses.Public6 = first.Next().String()
	}
	for _, p := range s.PrivateNet {
		if p.Network != nil {
			out.Addresses.Private = append(out.Addresses.Private, contract.PrivateAddress{Network: id(p.Network.ID), IP: address(p.IP)})
		}
	}
	for _, v := range volumes {
		if v.server == s.ID {
			out.Volumes = append(out.Volumes, contract.AttachedVolume{Ref: contract.Ref{ID: id(v.ID), Location: place(v.Location)},
				Role: v.Labels[contract.LabelRole], Device: v.LinuxDevice, SizeGb: v.Size})
		}
	}
	return out
}

func listServers(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.ServersResult, error) {
	out := contract.ServersResult{Servers: []contract.Server{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	servers, volumes, err := both(
		func() ([]*hcloud.Server, error) { return allServers(ctx, h, p.Labels) },
		func() ([]volume, error) { return allVolumes(ctx, h, nil) })
	for _, s := range servers {
		out.Servers = append(out.Servers, said(s, volumes))
	}
	return out, err
}

func allServers(ctx context.Context, h *hcloud.Client, labels contract.Labels) ([]*hcloud.Server, error) {
	found, err := h.Server.AllWithOpts(ctx, hcloud.ServerListOpts{ListOpts: chosen(labels)})
	return all(ctx, found, err)
}

func getServer(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Server, error) {
	h, err := open(c)
	if err != nil {
		return contract.Server{}, err
	}
	s, volumes, err := both(
		func() (*hcloud.Server, error) { return one(ctx, p.Ref, h.Server.GetByID) },
		func() ([]volume, error) { return allVolumes(ctx, h, nil) })
	if err != nil {
		return contract.Server{}, err
	}
	return said(s, volumes), nil
}

// both asks two things at the same time.
func both[A, B any](a func() (A, error), b func() (B, error)) (A, B, error) {
	type answer struct {
		b   B
		err error
	}
	later := make(chan answer, 1)
	go func() { v, err := b(); later <- answer{v, err} }()
	first, err := a()
	second := <-later
	if err == nil {
		err = second.err
	}
	return first, second.b, err
}

func allKeys(ctx context.Context, h *hcloud.Client, labels contract.Labels) ([]*hcloud.SSHKey, error) {
	found, err := h.SSHKey.AllWithOpts(ctx, hcloud.SSHKeyListOpts{ListOpts: chosen(labels)})
	return all(ctx, found, err)
}

func listKeys(ctx context.Context, c *protocol.Connection, _ module.None) (contract.SSHKeysResult, error) {
	out := contract.SSHKeysResult{Keys: []contract.SSHKey{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := allKeys(ctx, h, nil)
	for _, k := range found {
		out.Keys = append(out.Keys, contract.SSHKey{Ref: contract.Ref{ID: id(k.ID)}, Name: k.Name, PublicKey: k.PublicKey,
			Fingerprint: k.Fingerprint, Labels: labels(k.Labels), CreatedAt: moment(k.Created)})
	}
	return out, err
}

// traffic is counted by Hetzner from the first day of the month.
func traffic(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Traffic, error) {
	h, err := open(c)
	if err != nil {
		return contract.Traffic{}, err
	}
	s, err := one(ctx, p.Ref, h.Server.GetByID)
	if err != nil {
		return contract.Traffic{}, err
	}
	now := time.Now().UTC().Truncate(time.Second)
	return contract.Traffic{OutboundBytes: int64(s.OutgoingTraffic), InboundBytes: int64(s.IngoingTraffic), IncludedBytes: int64(s.IncludedTraffic),
		From: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), To: now}, nil
}

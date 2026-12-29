package hetzner

import (
	"context"
	"net/netip"
	"strconv"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

const initialUser = "root"

var statuses = map[string]contract.ServerStatus{
	"initializing": contract.ServerCreating, "starting": contract.ServerStarting, "running": contract.ServerRunning,
	"stopping": contract.ServerStopping, "off": contract.ServerStopped, "deleting": contract.ServerDeleting,
	"rebuilding": contract.ServerRebuilding,
}

type server struct {
	ID       int64           `json:"id"`
	Name     string          `json:"name"`
	Status   string          `json:"status"`
	Created  *time.Time      `json:"created"`
	Location location        `json:"location"`
	Type     serverType      `json:"server_type"`
	Labels   contract.Labels `json:"labels"`
	Rescue   bool            `json:"rescue_enabled"`
	Public   struct {
		V4 *struct {
			IP string `json:"ip"`
		} `json:"ipv4"`
		V6 *struct {
			IP string `json:"ip"`
		} `json:"ipv6"`
	} `json:"public_net"`
	Private []struct {
		Network int64  `json:"network"`
		IP      string `json:"ip"`
	} `json:"private_net"`
	Outgoing *int64 `json:"outgoing_traffic"`
	Ingoing  *int64 `json:"ingoing_traffic"`
	Included *int64 `json:"included_traffic"`
}

type volume struct {
	ID       int64           `json:"id"`
	Name     string          `json:"name"`
	Size     int             `json:"size"`
	Server   *int64          `json:"server"`
	Location location        `json:"location"`
	Device   string          `json:"linux_device"`
	Labels   contract.Labels `json:"labels"`
	Created  *time.Time      `json:"created"`
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

func labels(l contract.Labels) contract.Labels {
	if l == nil {
		return contract.Labels{}
	}
	return l
}

func (s server) said(volumes []volume) contract.Server {
	out := contract.Server{Ref: contract.Ref{ID: id(s.ID), Location: s.Location.Name}, Name: s.Name, Machine: s.Type.Name, Zone: s.Location.Name,
		Architecture: contract.Architecture(s.Type.Architecture), Status: statuses[s.Status], ProviderStatus: s.Status, Rescue: s.Rescue,
		Addresses: contract.Addresses{Public4Survives: true, Private: []contract.PrivateAddress{}}, Labels: labels(s.Labels),
		InitialUser: initialUser, CreatedAt: s.Created, Volumes: []contract.AttachedVolume{}}
	if out.Status == "" {
		out.Status = contract.ServerUnknown
	}
	if s.Public.V4 != nil {
		out.Addresses.Public4 = s.Public.V4.IP
	}
	// Hetzner gives a server a whole network and sets up its first address.
	if s.Public.V6 != nil {
		if p, err := netip.ParsePrefix(s.Public.V6.IP); err == nil {
			out.Addresses.Public6 = p.Addr().Next().String()
		}
	}
	for _, p := range s.Private {
		out.Addresses.Private = append(out.Addresses.Private, contract.PrivateAddress{Network: id(p.Network), IP: p.IP})
	}
	for _, v := range volumes {
		if v.Server != nil && *v.Server == s.ID {
			out.Volumes = append(out.Volumes, contract.AttachedVolume{Ref: contract.Ref{ID: id(v.ID), Location: v.Location.Name},
				Role: v.Labels[contract.LabelRole], Device: v.Device, SizeGb: v.Size})
		}
	}
	return out
}

const (
	serversPath = "/servers"
	volumesPath = "/volumes"
)

func listServers(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.ServersResult, error) {
	out := contract.ServersResult{Servers: []contract.Server{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	servers, volumes, err := both(
		func() ([]server, error) { return all[server](ctx, h, serversPath, "servers", selector(p.Labels)) },
		func() ([]volume, error) { return all[volume](ctx, h, volumesPath, "volumes", nil) })
	for _, s := range servers {
		out.Servers = append(out.Servers, s.said(volumes))
	}
	return out, err
}

func getServer(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Server, error) {
	h, err := open(c)
	if err != nil {
		return contract.Server{}, err
	}
	s, volumes, err := both(
		func() (server, error) { return one[server](ctx, h, serversPath, "server", p.Ref) },
		func() ([]volume, error) { return all[volume](ctx, h, volumesPath, "volumes", nil) })
	if err != nil {
		return contract.Server{}, err
	}
	return s.said(volumes), nil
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

func (v volume) said() contract.Volume {
	out := contract.Volume{Ref: contract.Ref{ID: id(v.ID), Location: v.Location.Name}, Name: v.Name, SizeGb: v.Size, Device: v.Device,
		Labels: labels(v.Labels), CreatedAt: v.Created}
	if v.Server != nil {
		out.Server = id(*v.Server)
	}
	return out
}

func listVolumes(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.VolumesResult, error) {
	out := contract.VolumesResult{Volumes: []contract.Volume{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := all[volume](ctx, h, volumesPath, "volumes", selector(p.Labels))
	for _, v := range found {
		out.Volumes = append(out.Volumes, v.said())
	}
	return out, err
}

func getVolume(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Volume, error) {
	h, err := open(c)
	if err != nil {
		return contract.Volume{}, err
	}
	v, err := one[volume](ctx, h, volumesPath, "volume", p.Ref)
	if err != nil {
		return contract.Volume{}, err
	}
	return v.said(), nil
}

type sshKey struct {
	ID          int64           `json:"id"`
	Name        string          `json:"name"`
	Fingerprint string          `json:"fingerprint"`
	PublicKey   string          `json:"public_key"`
	Labels      contract.Labels `json:"labels"`
	Created     *time.Time      `json:"created"`
}

func listKeys(ctx context.Context, c *protocol.Connection, _ module.None) (contract.SSHKeysResult, error) {
	out := contract.SSHKeysResult{Keys: []contract.SSHKey{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := all[sshKey](ctx, h, "/ssh_keys", "ssh_keys", nil)
	for _, k := range found {
		out.Keys = append(out.Keys, contract.SSHKey{Ref: contract.Ref{ID: id(k.ID)}, Name: k.Name, PublicKey: k.PublicKey,
			Fingerprint: k.Fingerprint, Labels: labels(k.Labels), CreatedAt: k.Created})
	}
	return out, err
}

// traffic is counted by Hetzner from the first day of the month.
func traffic(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Traffic, error) {
	h, err := open(c)
	if err != nil {
		return contract.Traffic{}, err
	}
	s, err := one[server](ctx, h, serversPath, "server", p.Ref)
	if err != nil {
		return contract.Traffic{}, err
	}
	n := func(v *int64) int64 {
		if v == nil {
			return 0
		}
		return *v
	}
	now := time.Now().UTC().Truncate(time.Second)
	return contract.Traffic{OutboundBytes: n(s.Outgoing), InboundBytes: n(s.Ingoing), IncludedBytes: n(s.Included),
		From: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), To: now}, nil
}

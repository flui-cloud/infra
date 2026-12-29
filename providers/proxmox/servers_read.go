package proxmox

import (
	"context"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// atOnce keeps a small Proxmox from being asked too much together.
var atOnce = make(chan struct{}, 8)

// known reads whose a virtual machine is. One that is not where the list said
// can have moved to another computer, which is not the same as being gone.
func (a account) known(ctx context.Context, t thing) (server, bool, error) {
	s, ours, err := a.look(ctx, t)
	if !protocol.Is(err, protocol.NotFound) {
		return s, ours, err
	}
	now, err := a.at(ctx, int(t.VMID.number()))
	if err != nil {
		return server{}, false, module.Gone(err)
	}
	s, ours, err = a.look(ctx, now)
	return s, ours, moved(err)
}

func moved(err error) error {
	if protocol.Is(err, protocol.NotFound) {
		return protocol.Errorf(protocol.Unavailable, "A server is moving from one computer of this Proxmox to another.")
	}
	return err
}

func (a account) look(ctx context.Context, t thing) (server, bool, error) {
	select {
	case atOnce <- struct{}{}:
		defer func() { <-atOnce }()
	case <-ctx.Done():
		return server{}, false, ctx.Err()
	}
	c, err := a.config(ctx, t)
	m, ours := marked(c)
	return server{thing: t, mark: m, config: c}, ours && int64(m.Number) == t.VMID.number(), err
}

// ours are the servers Flui made, of any installation.
func (a account) ours(ctx context.Context) ([]server, error) {
	all, err := a.servers(ctx)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(t thing) bool { return !listed(t.Tags, tag) })
	if len(all) == 0 {
		return []server{}, a.sees(ctx)
	}
	read, found := make([]server, len(all)), make([]bool, len(all))
	jobs := []func(ctx context.Context) error{}
	for i, t := range all {
		jobs = append(jobs, func(ctx context.Context) (err error) {
			read[i], found[i], err = a.known(ctx, t)
			return err
		})
	}
	err = module.Together(ctx, jobs...)
	out := []server{}
	for i := range read {
		if found[i] {
			out = append(out, read[i])
		}
	}
	return out, err
}

// server is the one with an id, wherever it runs now.
func (a account) server(ctx context.Context, ref contract.Ref) (server, error) {
	vmid, id, err := numbered(ref.ID, "server")
	if err != nil {
		return server{}, err
	}
	t, err := a.at(ctx, vmid)
	if err != nil {
		return server{}, err
	}
	s, ours, err := a.known(ctx, t)
	if err == nil && (!ours || s.ID != id) {
		err = protocol.Errorf(protocol.NotFound, "Proxmox has no such server.")
	}
	return s, err
}

func statusOf(s server, now current) (contract.ServerStatus, string) {
	lock := string(s.config["lock"])
	if lock == "" {
		lock = now.Lock
	}
	said := now.Status
	if now.QMP != "" {
		said = now.QMP
	}
	if lock != "" {
		said += " (" + lock + ")"
	}
	switch {
	case lock == "create" || lock == "clone" || lock == "import" || s.config["scsi0"] == "":
		return contract.ServerCreating, said
	case lock == "rollback":
		return contract.ServerRebuilding, said
	case now.QMP == "internal-error" || now.QMP == "io-error" || now.QMP == "guest-panicked":
		return contract.ServerFailed, said
	case now.Status == "running":
		return contract.ServerRunning, said
	case now.Status == "stopped":
		return contract.ServerStopped, said
	}
	return contract.ServerUnknown, said
}

// parts reads "a,b=c,d=e": the first piece may have no name.
func parts(value plain) (string, map[string]string) {
	first, out := "", map[string]string{}
	for i, piece := range strings.Split(string(value), ",") {
		k, v, named := strings.Cut(piece, "=")
		if named {
			out[k] = v
		} else if i == 0 {
			first = piece
		}
	}
	return first, out
}

// gigabytes reads the size of a disk, like 20G or 20480M.
func gigabytes(size string) int {
	if size == "" {
		return 0
	}
	n, err := strconv.ParseFloat(strings.TrimRight(size, "KMGT"), 64)
	if err != nil {
		return 0
	}
	switch size[len(size)-1] {
	case 'T':
		n *= 1 << 10
	case 'G':
	case 'M':
		n /= 1 << 10
	case 'K':
		n /= 1 << 20
	default:
		n /= 1 << 30
	}
	return int(n)
}

func slot(i int) string { return "scsi" + text(i+1) }

func device(i int) string { return "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-" + slot(i) }

// drives are the volumes that are there. One can have been taken off by hand.
func (s server) drives() []contract.AttachedVolume {
	out := []contract.AttachedVolume{}
	for i, d := range s.Volumes {
		if s.config[slot(i)] == "" {
			continue
		}
		_, with := parts(s.config[slot(i)])
		out = append(out, contract.AttachedVolume{Ref: contract.Ref{ID: s.id() + ":" + text(i+1), Location: s.Node}, Role: d.Role, Device: device(i), SizeGb: gigabytes(with["size"])})
	}
	return out
}

func addressesOf(c config) contract.Addresses {
	out := contract.Addresses{Private: []contract.PrivateAddress{}}
	_, with := parts(c["ipconfig0"])
	at, err := netip.ParsePrefix(with["ip"])
	if err != nil {
		return out
	}
	if ip := at.Addr(); inside(ip) {
		_, card := parts(c["net0"])
		out.Private = append(out.Private, contract.PrivateAddress{Network: card["bridge"], IP: ip.String()})
	} else {
		out.Public4, out.Public4Survives = ip.String(), true
	}
	return out
}

// shared are the addresses a provider gives behind its own router.
var shared = netip.MustParsePrefix("100.64.0.0/10")

func inside(ip netip.Addr) bool { return ip.IsPrivate() || shared.Contains(ip) }

func made(c config) *time.Time {
	_, with := parts(c["meta"])
	n, err := strconv.ParseInt(with["ctime"], 10, 64)
	if err != nil {
		return nil
	}
	return new(time.Unix(n, 0).UTC())
}

func toServer(s server, now current) contract.Server {
	out := contract.Server{Ref: s.ref(), Name: s.Name, Machine: machineOf(s.config), Zone: s.Node, Architecture: contract.X86, Addresses: addressesOf(s.config),
		Labels: s.Labels, InitialUser: initialUser, CreatedAt: made(s.config), Volumes: s.drives()}
	if user := string(s.config["ciuser"]); user != "" {
		out.InitialUser = user
	}
	out.Status, out.ProviderStatus = statusOf(s, now)
	return out
}

func (a account) full(ctx context.Context, s server) (contract.Server, error) {
	now, err := a.current(ctx, s.thing)
	if protocol.Is(err, protocol.NotFound) {
		if s, err = a.server(ctx, s.ref()); err != nil {
			return contract.Server{}, err
		}
		now, err = a.now(ctx, s)
	}
	return toServer(s, now), err
}

// now is whether a server that was there a moment ago is on.
func (a account) now(ctx context.Context, s server) (current, error) {
	c, err := a.current(ctx, s.thing)
	return c, moved(err)
}

func listServers(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.ServersResult, error) {
	out := contract.ServersResult{Servers: []contract.Server{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	all, err := a.ours(ctx)
	if err != nil {
		return out, err
	}
	all = slices.DeleteFunc(all, func(s server) bool { return !s.carries(p.Labels) })
	read, gone := make([]contract.Server, len(all)), make([]bool, len(all))
	jobs := []func(ctx context.Context) error{}
	for i, s := range all {
		jobs = append(jobs, func(ctx context.Context) (err error) {
			read[i], err = a.full(ctx, s)
			gone[i] = protocol.Is(err, protocol.NotFound)
			return module.Gone(err)
		})
	}
	err = module.Together(ctx, jobs...)
	for i := range read {
		if !gone[i] {
			out.Servers = append(out.Servers, read[i])
		}
	}
	return out, err
}

func getServer(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Server, error) {
	a, err := open(c)
	if err != nil {
		return contract.Server{}, err
	}
	s, err := a.server(ctx, p.Ref)
	if err != nil {
		return contract.Server{}, err
	}
	return a.full(ctx, s)
}

package proxmox

import (
	"context"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// plan refuses what cannot be made before anything is.
func plan(ctx context.Context, a account, op *making) (steps.Next, error) {
	p := op.Params
	size, err := profileOf(p.Machine)
	if err != nil {
		return steps.Next{}, err
	}
	if _, _, err := imageFor(p.Image); err != nil {
		return steps.Next{}, err
	}
	if err := possible(p); err != nil {
		return steps.Next{}, err
	}
	if len(p.Networks) > 0 {
		if _, err := addressFor(p); err != nil {
			return steps.Next{}, err
		}
	}
	if _, err := notesFor(op, highest); err != nil {
		return steps.Next{}, err
	}
	all, err := a.ours(ctx)
	if err != nil {
		return steps.Next{}, err
	}
	for _, s := range all {
		if s.carries(mine(op)) {
			// An earlier try made it, so it has its place already.
			op.State.Mark, op.State.Node = s.ID, s.Node
			return steps.Go("image"), a.place(ctx, s.Node, &op.State)
		}
	}
	if len(p.Networks) > 0 {
		err = unused(all, p.Networks[0].Address.IP)
	} else {
		_, err = a.lines(ctx, op)
	}
	if err != nil {
		return steps.Next{}, err
	}
	nodes, err := a.nodes(ctx)
	if err != nil {
		return steps.Next{}, err
	}
	at := slices.IndexFunc(nodes, func(n thing) bool { return n.Node == p.Location })
	if at < 0 {
		return steps.Next{}, protocol.Invalid("location", "This Proxmox has no computer named %q.", p.Location)
	}
	if err := room(nodes[at], size); err != nil {
		return steps.Next{}, err
	}
	op.State.Node = p.Location
	return steps.Go("image"), a.place(ctx, p.Location, &op.State)
}

func possible(p contract.CreateServerParams) error {
	switch {
	case p.Bootstrap != nil:
		return protocol.Invalid("bootstrap", "Proxmox cannot give a server its first script. Flui sends it over SSH once the server is on.")
	case p.PublicAddress != "":
		return protocol.Invalid("publicAddress", "Proxmox has no addresses to give. Say which one the server gets.")
	case len(p.Firewalls) > 0:
		return protocol.Invalid("firewalls", "This module has no firewalls. Flui sets one up inside the server.")
	case len(p.SSHKeys) == 0:
		return protocol.Invalid("sshKeys", "Without an SSH key nobody could enter the server.")
	case p.DiskGb != 0 && p.DiskGb < smallest:
		return protocol.Invalid("diskGb", "The disk of the system takes at least %d GB.", smallest)
	case len(p.Volumes) > maxVolumes:
		return protocol.Invalid("volumes", "A server takes up to %d volumes.", maxVolumes)
	}
	for _, k := range p.SSHKeys {
		if strings.TrimSpace(k.PublicKey) == "" || strings.ContainsAny(strings.TrimSpace(k.PublicKey), "\r\n") {
			return protocol.Invalid("sshKeys", "The SSH key %q is not a public key on one line.", k.Name)
		}
	}
	for _, v := range p.Volumes {
		if v.SizeGb < 1 {
			return protocol.Invalid("volumes", "A volume takes at least 1 GB.")
		}
	}
	return nil
}

// addressFor is the network of a new server in the words of Proxmox.
func addressFor(p contract.CreateServerParams) (url.Values, error) {
	if len(p.Networks) != 1 || p.Networks[0].Address == nil {
		return nil, protocol.Invalid("networks", "Say which address the server gets on the network of Proxmox: one address, with its range and its gateway.")
	}
	a := p.Networks[0].Address
	ip, err := netip.ParseAddr(a.IP)
	if err != nil || !ip.Is4() || a.Prefix < 1 || a.Prefix > 32 {
		return nil, protocol.Invalid("networks", "%s/%d is not an IPv4 address with its range.", a.IP, a.Prefix)
	}
	line := "ip=" + netip.PrefixFrom(ip, a.Prefix).String()
	if a.Gateway != "" {
		gateway, err := netip.ParseAddr(a.Gateway)
		if err != nil || !gateway.Is4() {
			return nil, protocol.Invalid("networks", "%q is not the IPv4 address of a gateway.", a.Gateway)
		}
		line += ",gw=" + gateway.String()
	}
	out := url.Values{"ipconfig0": {line}}
	for _, d := range a.DNS {
		if _, err := netip.ParseAddr(d); err != nil {
			return nil, protocol.Invalid("networks", "%q is not the address of a DNS server.", d)
		}
	}
	if len(a.DNS) > 0 {
		out.Set("nameserver", strings.Join(a.DNS, " "))
	}
	return out, nil
}

// unused keeps two servers of Flui from having the same address, which Proxmox
// would let pass.
func unused(all []server, ip string) error {
	for _, s := range all {
		if _, with := parts(s.config["ipconfig0"]); strings.HasPrefix(with["ip"], ip+"/") {
			return protocol.Errorf(protocol.Conflict, "The server %s already has the address %s.", s.Name, ip)
		}
	}
	return nil
}

func room(n thing, size profile) error {
	if n.Status != "online" {
		return protocol.Errorf(protocol.Unavailable, "%s is off, or does not answer.", n.Node)
	}
	if why := size.fits(n); why != "" {
		return protocol.Invalid("machine", "%s", why)
	}
	if n.free() < int64(size.memory)*gigabyte {
		return protocol.Errorf(protocol.Capacity, "%s has %d GB of memory free, and this server takes %d.", n.Node, n.free()/gigabyte, size.memory)
	}
	return nil
}

func notesFor(op *making, vmid int) (string, error) {
	m := mark{ID: op.State.Mark, Number: vmid, Name: op.Params.Name, Labels: op.Labels(mainRole, op.Params.Labels)}
	for _, v := range op.Params.Volumes {
		m.Volumes = append(m.Volumes, disk{Role: v.Role, Name: v.Name, Labels: v.Labels})
	}
	return m.notes()
}

var unnameable = regexp.MustCompile(`[^a-z0-9-]+`)

// hostname is the name a server knows itself by.
func hostname(name string) string {
	out := strings.Trim(unnameable.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(out) > 63 {
		out = strings.TrimRight(out[:63], "-")
	}
	if out == "" {
		return "flui"
	}
	return out
}

// written is a key as Proxmox wants it: once more encoded, with %20 for a space.
func written(keys []contract.ServerKey) string {
	all := []string{}
	for _, k := range keys {
		all = append(all, strings.TrimSpace(k.PublicKey))
	}
	return strings.ReplaceAll(url.QueryEscape(strings.Join(all, "\n")), "+", "%20")
}

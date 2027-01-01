package proxmox

import (
	"context"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// pool is the addresses a person keeps free for the servers of Flui. Proxmox
// has none to give, and cannot say which ones its network uses.
type pool struct {
	from, to netip.Addr
	prefix   int
	gateway  string
	dns      []string
}

// poolOf reads "192.168.1.50-192.168.1.80/24" with its gateway and, when the
// network has its own, the addresses of its DNS servers.
func poolOf(addresses, gateway, dns string) (*pool, error) {
	if addresses == "" {
		return nil, nil
	}
	wrong := protocol.Invalid("addresses", "Write the first and the last free address, and the size of the network, for example 192.168.1.50-192.168.1.80/24.")
	between, size, sized := strings.Cut(strings.ReplaceAll(addresses, " ", ""), "/")
	first, last, both := strings.Cut(between, "-")
	from, err := netip.ParseAddr(first)
	to, err2 := netip.ParseAddr(last)
	prefix, err3 := strconv.Atoi(size)
	if !sized || !both || err != nil || err2 != nil || err3 != nil || !from.Is4() || !to.Is4() || to.Less(from) {
		return nil, wrong
	}
	network, err := from.Prefix(prefix)
	if err != nil || prefix < 8 || !network.Contains(to) {
		return nil, wrong
	}
	if prefix < 31 && (from == network.Masked().Addr() || !network.Contains(to.Next())) {
		return nil, protocol.Invalid("addresses", "The first and the last address of a network cannot be given to a server. Leave them out.")
	}
	way, err := netip.ParseAddr(gateway)
	if err != nil || !network.Contains(way) {
		return nil, protocol.Invalid("gateway", "The gateway is the address of the router, inside the same network, for example 192.168.1.1.")
	}
	if !way.Less(from) && !to.Less(way) {
		return nil, protocol.Invalid("addresses", "The gateway %s is one of the free addresses.", gateway)
	}
	p := &pool{from: from, to: to, prefix: prefix, gateway: gateway, dns: strings.FieldsFunc(dns, func(r rune) bool { return r == ',' || r == ' ' })}
	if len(p.dns) == 0 {
		p.dns = []string{"9.9.9.10", "1.1.1.1"}
	}
	for _, d := range p.dns {
		if _, err := netip.ParseAddr(d); err != nil {
			return nil, protocol.Invalid("dns", "%q is not the address of a DNS server.", d)
		}
	}
	return p, nil
}

func (p *pool) free(all []server, promised func(ip string) bool) (*contract.AssignedAddress, error) {
	for ip := p.from; !p.to.Less(ip); ip = ip.Next() {
		if unused(all, ip.String()) == nil && !promised(ip.String()) {
			return &contract.AssignedAddress{IP: ip.String(), Prefix: p.prefix, Gateway: p.gateway, DNS: p.dns}, nil
		}
	}
	return nil, protocol.Errorf(protocol.Capacity, "Every address from %s to %s is taken by a server. Give Flui more of them in the connection to Proxmox.", p.from, p.to)
}

// lines is the network of a new server: the address asked for, or a free one.
func (a account) lines(ctx context.Context, op *making) (url.Values, error) {
	p := op.Params
	if len(p.Networks) > 0 {
		return addressFor(p)
	}
	if a.pool == nil {
		return nil, protocol.Invalid("addresses", "The connection to Proxmox does not say which addresses are free for servers.")
	}
	free, err := promised.choose(ctx, a, op.State.Mark)
	if err != nil {
		return nil, err
	}
	p.Networks = []contract.ServerNetwork{{Address: free}}
	return addressFor(p)
}

// before is whether a server keeps an address that another one has too.
func (a account) before(ctx context.Context, one, other server) (bool, error) {
	if one.Number < other.Number {
		return true, nil
	}
	now, err := a.now(ctx, one)
	return err == nil && now.Status == "running", err
}

// apart gives a server about to start another address, when one that is on, or
// has a lower number, has the same: made together, both saw it free. Nothing
// when there is nothing to do.
func (a account) apart(ctx context.Context, op *making, s server) (url.Values, error) {
	if len(op.Params.Networks) > 0 || a.pool == nil {
		return nil, nil
	}
	all, err := a.ours(ctx)
	if err != nil {
		return nil, err
	}
	_, own := parts(s.config["ipconfig0"])
	for _, other := range all {
		_, with := parts(other.config["ipconfig0"])
		if other.Number == s.Number || with["ip"] != own["ip"] {
			continue
		}
		if first, err := a.before(ctx, other, s); err != nil {
			return nil, err
		} else if !first {
			continue
		}
		free, err := promised.choose(ctx, a, s.ID)
		if err != nil {
			return nil, err
		}
		p := op.Params
		p.Networks = []contract.ServerNetwork{{Address: free}}
		form, err := addressFor(p)
		if err == nil {
			form.Set("digest", string(s.config["digest"]))
		}
		return form, err
	}
	return nil, nil
}

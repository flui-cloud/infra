package vultr

import (
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// line is one rule for one range, which is how Vultr keeps them.
type line struct {
	protocol, port, peer string
}

const (
	allPorts = "1:65535"
	maxNote  = 100
	// closedNote is on the rule that stands in when there is none.
	closedNote = "flui: nothing comes in"
)

// closed lets in nothing that can arrive. Vultr does not enforce a firewall
// without rules: it would let everything in.
var closed = line{"tcp", "9", "127.0.0.1/32"}

// lines turns Flui's rules into Vultr's.
func lines(rules []contract.Rule) (map[line]string, error) {
	out := map[line]string{}
	for i, r := range rules {
		made, err := ruled("rules["+strconv.Itoa(i)+"]", r)
		if err != nil {
			return nil, err
		}
		for _, l := range made {
			out[l] = strings.ToValidUTF8(r.Description[:min(len(r.Description), maxNote)], "")
		}
	}
	if len(out) == 0 {
		out[closed] = closedNote
	}
	return out, nil
}

// ruled is one rule as Vultr keeps it. A server's way out is always open, so a
// rule that opens it is as good as done and one that limits it is refused.
func ruled(field string, r contract.Rule) ([]line, error) {
	kind := strings.ToLower(r.Protocol)
	if kind != "tcp" && kind != "udp" && kind != "icmp" {
		return nil, protocol.Invalid(field, "Vultr has no rule for %q.", r.Protocol)
	}
	port := ""
	if kind != "icmp" {
		var err error
		if port, err = ports(field, r.Port); err != nil {
			return nil, err
		}
	}
	peers, err := ranges(field, r.Peers)
	if err != nil {
		return nil, err
	}
	switch r.Direction {
	case "in":
		out := make([]line, 0, len(peers))
		for _, p := range peers {
			out = append(out, line{kind, port, p.String()})
		}
		return out, nil
	case "out":
		everybody := slices.ContainsFunc(peers, func(p netip.Prefix) bool { return p.Bits() == 0 })
		if !everybody || port != "" && port != allPorts {
			return nil, protocol.Invalid(field, "Vultr cannot limit what goes out of a server.")
		}
		return nil, nil
	}
	return nil, protocol.Invalid(field, "A rule is for what comes in or for what goes out.")
}

func ports(field, asked string) (string, error) {
	if asked == "" || asked == "any" {
		return allPorts, nil
	}
	first, last, ranged := strings.Cut(asked, "-")
	from, bad := strconv.Atoi(first)
	to := from
	if ranged {
		var worse error
		if to, worse = strconv.Atoi(last); worse != nil {
			bad = worse
		}
	}
	if bad != nil || from < 0 || to > 65535 || from > to {
		return "", protocol.Invalid(field, "%q is not a port or a range of ports.", asked)
	}
	return spoken(max(from, 1), max(to, 1)), nil
}

func spoken(from, to int) string {
	if from == to {
		return strconv.Itoa(from)
	}
	return strconv.Itoa(from) + ":" + strconv.Itoa(to)
}

func ranges(field string, peers []string) ([]netip.Prefix, error) {
	if len(peers) == 0 {
		return nil, protocol.Invalid(field, "The rule does not say for which addresses.")
	}
	out := []netip.Prefix{}
	for _, peer := range peers {
		p, err := netip.ParsePrefix(peer)
		if err != nil {
			ip, bad := netip.ParseAddr(peer)
			if bad != nil {
				return nil, protocol.Invalid(field, "%q is not an address or a range of addresses.", peer)
			}
			p = netip.PrefixFrom(ip.Unmap().WithZone(""), ip.Unmap().BitLen())
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// lineOf reads one of Vultr's rules. A rule for somebody Vultr knows by name
// keeps that name in place of a range.
func lineOf(r govultr.FirewallRule) line {
	l := line{protocol: strings.ToLower(r.Protocol), port: strings.ReplaceAll(strings.ReplaceAll(r.Port, " ", ""), "-", ":")}
	if l.port == "0" || l.protocol == "icmp" {
		l.port = ""
	}
	if from, to, ranged := strings.Cut(l.port, ":"); ranged && from == to {
		l.port = from
	}
	l.peer = r.Subnet + "/" + strconv.Itoa(r.SubnetSize)
	if p, err := netip.ParsePrefix(l.peer); err == nil {
		l.peer = p.Masked().String()
	}
	if r.Source != "" && r.Source != "anywhere" && r.SubnetSize == 0 {
		l.peer = r.Source
	}
	return l
}

func request(l line, note string) *govultr.FirewallRuleReq {
	p := netip.MustParsePrefix(l.peer)
	out := &govultr.FirewallRuleReq{IPType: "v4", Protocol: l.protocol, Subnet: p.Addr().String(), SubnetSize: p.Bits(), Port: l.port, Notes: note}
	if p.Addr().Is6() {
		out.IPType = "v6"
	}
	return out
}

// rules puts together what differs only by the range.
func rules(found []govultr.FirewallRule) []contract.Rule {
	out := []contract.Rule{}
	for _, r := range found {
		l := lineOf(r)
		if l == closed && r.Notes == closedNote {
			continue
		}
		port := strings.ReplaceAll(l.port, ":", "-")
		if l.port == allPorts {
			port = "any"
		}
		i := slices.IndexFunc(out, func(o contract.Rule) bool {
			return o.Protocol == l.protocol && o.Port == port && o.Description == r.Notes
		})
		if i < 0 {
			out = append(out, contract.Rule{Description: r.Notes, Direction: "in", Protocol: l.protocol, Port: port, Peers: []string{}})
			i = len(out) - 1
		}
		if !slices.Contains(out[i].Peers, l.peer) {
			out[i].Peers = append(out[i].Peers, l.peer)
		}
	}
	return out
}

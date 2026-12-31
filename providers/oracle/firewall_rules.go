package oracle

import (
	"cmp"
	"context"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// Oracle names protocols by their number.
const (
	icmp, tcp, udp, icmp6 = "1", "6", "17", "58"
	// maxRules is what a firewall holds, one for every range of addresses, and
	// atOnce what one call takes.
	maxRules = 120
	atOnce   = 25
	maxNote  = 255
)

// line is one rule for one range, which is how Oracle keeps them.
type line struct {
	protocol, port, peer string
}

// lines turns Flui's rules into Oracle's. In a network without IPv6 Oracle
// takes no rule for its addresses, and none is missed: nobody arrives by them.
func lines(rules []contract.Rule, n core.Vcn) (map[line]string, error) {
	six := len(n.Ipv6CidrBlocks)+len(n.Ipv6PrivateCidrBlocks) > 0
	out := map[line]string{}
	for i, r := range rules {
		made, err := ruled("rules["+strconv.Itoa(i)+"]", r)
		if err != nil {
			return nil, err
		}
		for _, l := range made {
			if !six && strings.Contains(l.peer, ":") {
				continue
			}
			out[l] = strings.ToValidUTF8(r.Description[:min(len(r.Description), maxNote)], "")
		}
	}
	if len(out) > maxRules {
		return nil, protocol.Invalid("rules", "These rules are %d at Oracle Cloud, one for every range of addresses, and a firewall takes %d.", len(out), maxRules)
	}
	return out, nil
}

// numbers is how Oracle calls the protocols.
var numbers = map[string]string{"tcp": tcp, "udp": udp, "icmp": icmp, "any": "all", "all": "all"}

// ruled is one rule as Oracle keeps it. The way out of a server is always
// open, so a rule that opens it is as good as done and one that limits it is
// refused.
func ruled(field string, r contract.Rule) ([]line, error) {
	from, to, err := module.Ports(field, r)
	if err != nil {
		return nil, err
	}
	number, known := numbers[strings.ToLower(r.Protocol)]
	if !known {
		return nil, protocol.Invalid(field, "This module has no rule for %q.", r.Protocol)
	}
	port := ""
	if all := from == 0 && to == 65535; !all && (number == tcp || number == udp) {
		port = strconv.Itoa(max(from, 1)) + "-" + strconv.Itoa(to)
	}
	if r.Direction != "in" && r.Direction != "out" {
		return nil, protocol.Invalid(field, "A rule is for what comes in or for what goes out.")
	}
	out, everybody, err := peered(field, number, port, r.Peers)
	if err != nil || r.Direction == "in" {
		return out, err
	}
	if !everybody || port != "" {
		return nil, protocol.Invalid(field, "This module cannot limit what goes out of a server at Oracle Cloud.")
	}
	return nil, nil
}

// peered is a line for each range of addresses, and whether one of them is
// everybody.
func peered(field, number, port string, peers []string) ([]line, bool, error) {
	if len(peers) == 0 {
		return nil, false, protocol.Invalid(field, "The rule does not say for which addresses.")
	}
	out, everybody := []line{}, false
	for _, peer := range peers {
		p, err := module.Addresses(field, peer)
		if err != nil {
			return nil, false, err
		}
		everybody = everybody || p.Bits() == 0
		l := line{number, port, p.String()}
		if number == icmp && p.Addr().Is6() {
			l.protocol = icmp6
		}
		out = append(out, l)
	}
	return out, everybody, nil
}

func portRange(p *core.PortRange) string {
	if p == nil {
		return ""
	}
	return strconv.Itoa(value(p.Min)) + "-" + strconv.Itoa(value(p.Max))
}

// lineOf reads a rule back, or says that it is not one Flui can have made.
func lineOf(r core.SecurityRule) (line, bool) {
	l := line{protocol: value(r.Protocol), peer: value(r.Source)}
	if p, err := netip.ParsePrefix(l.peer); err == nil {
		l.peer = p.Masked().String()
	}
	odd := value(r.IsStateless) || r.SourceType != "" && r.SourceType != core.SecurityRuleSourceTypeCidrBlock
	switch {
	case r.TcpOptions != nil:
		l.port, odd = portRange(r.TcpOptions.DestinationPortRange), odd || r.TcpOptions.SourcePortRange != nil
	case r.UdpOptions != nil:
		l.port, odd = portRange(r.UdpOptions.DestinationPortRange), odd || r.UdpOptions.SourcePortRange != nil
	case r.IcmpOptions != nil:
		odd = true
	}
	return l, !odd && r.Direction == core.SecurityRuleDirectionIngress
}

func (l line) ports() *core.PortRange {
	from, to, ranged := strings.Cut(l.port, "-")
	if !ranged {
		return nil
	}
	first, _ := strconv.Atoi(from)
	last, _ := strconv.Atoi(to)
	return &core.PortRange{Min: &first, Max: &last}
}

func (l line) request(note string) core.AddSecurityRuleDetails {
	out := core.AddSecurityRuleDetails{Direction: core.AddSecurityRuleDetailsDirectionIngress, Protocol: &l.protocol, Source: &l.peer,
		SourceType: core.AddSecurityRuleDetailsSourceTypeCidrBlock, IsStateless: new(false)}
	if note != "" {
		out.Description = &note
	}
	if ports := l.ports(); ports != nil && l.protocol == tcp {
		out.TcpOptions = &core.TcpOptions{DestinationPortRange: ports}
	} else if ports != nil {
		out.UdpOptions = &core.UdpOptions{DestinationPortRange: ports}
	}
	return out
}

// spoken puts back in Flui's words what Oracle keeps, joining what was parted.
func spoken(all []core.SecurityRule) []contract.Rule {
	out := []contract.Rule{}
	for _, one := range all {
		l, plain := lineOf(one)
		if !plain {
			continue
		}
		r := contract.Rule{Description: value(one.Description), Direction: "in", Port: cmp.Or(l.port, "any")}
		if from, to, _ := strings.Cut(l.port, "-"); from == to && from != "" {
			r.Port = from
		}
		switch l.protocol {
		case tcp:
			r.Protocol = "tcp"
		case udp:
			r.Protocol = "udp"
		case icmp, icmp6:
			r.Protocol, r.Port = "icmp", ""
		case "all":
			r.Protocol, r.Port = "any", ""
		default:
			continue
		}
		same := slices.IndexFunc(out, func(o contract.Rule) bool {
			return o.Description == r.Description && o.Protocol == r.Protocol && o.Port == r.Port
		})
		if same < 0 {
			out, same = append(out, r), len(out)
		}
		out[same].Peers = append(out[same].Peers, l.peer)
	}
	for _, r := range out {
		slices.Sort(r.Peers)
	}
	slices.SortStableFunc(out, func(x, y contract.Rule) int {
		return cmp.Or(cmp.Compare(x.Protocol, y.Protocol), cmp.Compare(firstPort(x), firstPort(y)), cmp.Compare(x.Description, y.Description))
	})
	return out
}

func firstPort(r contract.Rule) int {
	first, _, _ := strings.Cut(r.Port, "-")
	n, _ := strconv.Atoi(first)
	return n
}

// ruling makes one change, and says whether there was none to make. What is
// missing comes before what is not wanted: cut short in between, the servers
// can still be reached. Only a full firewall first gives up some of what it
// has. A note that changed is written again on the rule it is on.
func (r region) ruling(ctx context.Context, g core.NetworkSecurityGroup, rules []contract.Rule) (bool, error) {
	wall := value(g.Id)
	networks, err := r.networks(ctx)
	if err != nil {
		return false, err
	}
	at := slices.IndexFunc(networks, func(n core.Vcn) bool { return value(n.Id) == value(g.VcnId) })
	if at < 0 {
		return false, protocol.Errorf(protocol.Conflict, "The network of the firewall %s is gone.", value(g.DisplayName))
	}
	wanted, err := lines(rules, networks[at])
	if err != nil {
		return false, err
	}
	have, err := r.rules(ctx, wall)
	if err != nil {
		return false, err
	}
	extra, renamed := []string{}, []core.UpdateSecurityRuleDetails{}
	for _, one := range have {
		l, plain := lineOf(one)
		note, keep := wanted[l]
		if !plain || !keep {
			extra = append(extra, value(one.Id))
			continue
		}
		delete(wanted, l)
		if note != value(one.Description) {
			renamed = append(renamed, l.rename(value(one.Id), note))
		}
	}
	room := min(maxRules-len(have), atOnce)
	switch {
	case len(wanted) > 0 && (room > 0 || len(extra) == 0):
		return false, r.addRules(ctx, wall, wanted, max(room, 1))
	case len(extra) > 0:
		return false, r.dropRules(ctx, wall, extra[:min(len(extra), atOnce)])
	case len(renamed) > 0:
		_, err := r.network.UpdateNetworkSecurityGroupSecurityRules(ctx, core.UpdateNetworkSecurityGroupSecurityRulesRequest{NetworkSecurityGroupId: &wall,
			UpdateNetworkSecurityGroupSecurityRulesDetails: core.UpdateNetworkSecurityGroupSecurityRulesDetails{SecurityRules: renamed[:min(len(renamed), atOnce)]}})
		return false, said(err)
	}
	return true, nil
}

func (l line) rename(id, note string) core.UpdateSecurityRuleDetails {
	as := l.request("")
	return core.UpdateSecurityRuleDetails{Id: &id, Direction: core.UpdateSecurityRuleDetailsDirectionIngress, Protocol: as.Protocol, Source: as.Source,
		SourceType: core.UpdateSecurityRuleDetailsSourceTypeCidrBlock, IsStateless: as.IsStateless, TcpOptions: as.TcpOptions, UdpOptions: as.UdpOptions, Description: &note}
}

func (r region) addRules(ctx context.Context, wall string, wanted map[line]string, most int) error {
	order := []line{}
	for l := range wanted {
		order = append(order, l)
	}
	slices.SortFunc(order, func(x, y line) int {
		return strings.Compare(x.protocol+" "+x.port+" "+x.peer, y.protocol+" "+y.port+" "+y.peer)
	})
	out := []core.AddSecurityRuleDetails{}
	for _, l := range order[:min(len(order), most)] {
		out = append(out, l.request(wanted[l]))
	}
	_, err := r.network.AddNetworkSecurityGroupSecurityRules(ctx, core.AddNetworkSecurityGroupSecurityRulesRequest{NetworkSecurityGroupId: &wall,
		AddNetworkSecurityGroupSecurityRulesDetails: core.AddNetworkSecurityGroupSecurityRulesDetails{SecurityRules: out}})
	return said(err)
}

func (r region) dropRules(ctx context.Context, wall string, ids []string) error {
	_, err := r.network.RemoveNetworkSecurityGroupSecurityRules(ctx, core.RemoveNetworkSecurityGroupSecurityRulesRequest{NetworkSecurityGroupId: &wall,
		RemoveNetworkSecurityGroupSecurityRulesDetails: core.RemoveNetworkSecurityGroupSecurityRulesDetails{SecurityRuleIds: ids}})
	return said(err)
}

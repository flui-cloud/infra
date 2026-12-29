package azure

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v13"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

const (
	// Azure reads the rules in order, and a lower number comes first.
	firstRule, lastRule = 100, 4096
	maxRules            = 990
	maxNote             = 140
	shutName            = "shut"
	everything          = "*"
)

// line is one rule for one range of addresses. Azure would take many ranges in
// one, but not of both kinds.
type line struct {
	out                  bool
	protocol, port, peer string
}

type noted struct {
	line
	note string
}

// lines turns Flui's rules into Azure's.
func lines(rules []contract.Rule) ([]noted, error) {
	out := []noted{}
	for i, r := range rules {
		made, err := ruled("rules["+strconv.Itoa(i)+"]", r)
		if err != nil {
			return nil, err
		}
		for _, l := range made {
			one := noted{l, strings.ToValidUTF8(r.Description[:min(len(r.Description), maxNote)], "")}
			if at := slices.IndexFunc(out, func(o noted) bool { return o.line == l }); at >= 0 {
				out[at] = one
				continue
			}
			out = append(out, one)
		}
	}
	if len(out) > maxRules {
		return nil, protocol.Invalid("rules", "These rules are %d in Azure, one for every range of addresses, and a firewall takes %d.", len(out), maxRules)
	}
	return out, nil
}

func ruled(field string, r contract.Rule) ([]line, error) {
	if r.Direction != "in" && r.Direction != "out" {
		return nil, protocol.Invalid(field, "A rule is for what comes in or for what goes out.")
	}
	from, to, err := module.Ports(field, r)
	if err != nil {
		return nil, err
	}
	one := line{out: r.Direction == "out", protocol: strings.ToLower(r.Protocol), port: everything}
	switch one.protocol {
	case "tcp", "udp":
		if from == to {
			one.port = strconv.Itoa(from)
		} else if from > 0 || to < 65535 {
			one.port = strconv.Itoa(from) + "-" + strconv.Itoa(to)
		}
	case "icmp":
	case "any", "all":
		one.protocol = everything
	default:
		return nil, protocol.Invalid(field, "This module has no rule for %q.", r.Protocol)
	}
	if len(r.Peers) == 0 {
		return nil, protocol.Invalid(field, "The rule does not say for which addresses.")
	}
	out := []line{}
	for _, peer := range r.Peers {
		p, err := module.Addresses(field, peer)
		if err != nil {
			return nil, err
		}
		// Azure has no rule for ICMP on IPv6, which the networks made here do
		// not have.
		if one.protocol == "icmp" && p.Addr().Is6() {
			continue
		}
		one.peer = p.String()
		out = append(out, one)
	}
	return out, nil
}

var protocols = map[string]armnetwork.SecurityRuleProtocol{"tcp": armnetwork.SecurityRuleProtocolTCP, "udp": armnetwork.SecurityRuleProtocolUDP,
	"icmp": armnetwork.SecurityRuleProtocolIcmp, everything: armnetwork.SecurityRuleProtocolAsterisk}

func (n noted) rule(priority int32) *armnetwork.SecurityRule {
	p := &armnetwork.SecurityRulePropertiesFormat{Access: new(armnetwork.SecurityRuleAccessAllow), Direction: new(armnetwork.SecurityRuleDirectionInbound), Priority: &priority,
		Protocol: new(protocols[n.protocol]), SourceAddressPrefix: &n.peer, SourcePortRange: new(everything), DestinationAddressPrefix: new(everything), DestinationPortRange: &n.port}
	if n.out {
		p.Direction = new(armnetwork.SecurityRuleDirectionOutbound)
		p.SourceAddressPrefix, p.DestinationAddressPrefix = p.DestinationAddressPrefix, p.SourceAddressPrefix
	}
	if n.note != "" {
		p.Description = &n.note
	}
	return &armnetwork.SecurityRule{Name: new("rule-" + strconv.Itoa(int(priority))), Properties: p}
}

// shut closes what no rule opens. Azure by itself lets in all of the private
// network, and lets out everything.
func shut(way armnetwork.SecurityRuleDirection) *armnetwork.SecurityRule {
	return &armnetwork.SecurityRule{Name: new(shutName + "-" + strings.ToLower(string(way))), Properties: &armnetwork.SecurityRulePropertiesFormat{
		Access: new(armnetwork.SecurityRuleAccessDeny), Direction: &way, Priority: new(int32(lastRule)), Protocol: new(armnetwork.SecurityRuleProtocolAsterisk),
		SourceAddressPrefix: new(everything), SourcePortRange: new(everything), DestinationAddressPrefix: new(everything), DestinationPortRange: new(everything)}}
}

// order is the whole list of rules, which is written all at once. What goes
// out is limited only when a rule says something about it.
func order(all []noted) []*armnetwork.SecurityRule {
	out, limited := []*armnetwork.SecurityRule{shut(armnetwork.SecurityRuleDirectionInbound)}, false
	for i, n := range all {
		out = append(out, n.rule(int32(firstRule+i)))
		limited = limited || n.out
	}
	if limited {
		out = append(out, shut(armnetwork.SecurityRuleDirectionOutbound))
	}
	return out
}

// readRule reads one back, or says that Flui cannot have made it.
func readRule(r *armnetwork.SecurityRule) (noted, bool) {
	p := orNew(r.Properties)
	n := noted{line{out: value(p.Direction) == armnetwork.SecurityRuleDirectionOutbound, protocol: strings.ToLower(string(value(p.Protocol))), port: value(p.DestinationPortRange), peer: value(p.SourceAddressPrefix)}, value(p.Description)}
	other := value(p.DestinationAddressPrefix)
	if n.out {
		n.peer, other = other, n.peer
	}
	if known, err := module.Addresses("", n.peer); err == nil {
		n.peer = known.String()
	}
	_, plain := protocols[n.protocol]
	return n, plain && value(p.Access) == armnetwork.SecurityRuleAccessAllow && n.port != "" && n.peer != "" && other == everything && value(p.SourcePortRange) == everything
}

// asOrdered says whether a firewall has these rules, in any order, and nothing
// else.
func asOrdered(have []*armnetwork.SecurityRule, wanted []noted) bool {
	left := map[noted]bool{}
	closed := map[armnetwork.SecurityRuleDirection]bool{armnetwork.SecurityRuleDirectionInbound: true}
	for _, n := range wanted {
		left[n] = true
		if n.out {
			closed[armnetwork.SecurityRuleDirectionOutbound] = true
		}
	}
	for _, r := range have {
		p := orNew(r.Properties)
		way := value(p.Direction)
		if value(p.Priority) == lastRule && value(p.Access) == armnetwork.SecurityRuleAccessDeny && value(p.Protocol) == armnetwork.SecurityRuleProtocolAsterisk && closed[way] {
			delete(closed, way)
			continue
		}
		n, plain := readRule(r)
		if !plain || !left[n] {
			return false
		}
		delete(left, n)
	}
	return len(left) == 0 && len(closed) == 0
}

// spoken puts back in Flui's words what Azure keeps, joining what was parted.
func spoken(all []*armnetwork.SecurityRule) []contract.Rule {
	out := []contract.Rule{}
	for _, one := range all {
		n, plain := readRule(one)
		if !plain {
			continue
		}
		r := contract.Rule{Description: n.note, Direction: "in", Protocol: n.protocol, Port: n.port}
		if n.out {
			r.Direction = "out"
		}
		if n.port == everything {
			r.Port = "any"
		}
		switch n.protocol {
		case "icmp":
			r.Port = ""
		case everything:
			r.Protocol, r.Port = "any", ""
		}
		same := slices.IndexFunc(out, func(o contract.Rule) bool {
			return o.Description == r.Description && o.Direction == r.Direction && o.Protocol == r.Protocol && o.Port == r.Port
		})
		if same < 0 {
			out, same = append(out, r), len(out)
		}
		out[same].Peers = append(out[same].Peers, n.peer)
	}
	for _, r := range out {
		slices.Sort(r.Peers)
	}
	slices.SortStableFunc(out, func(x, y contract.Rule) int {
		return cmp.Or(cmp.Compare(x.Direction, y.Direction), cmp.Compare(x.Protocol, y.Protocol), cmp.Compare(firstPort(x), firstPort(y)), cmp.Compare(x.Description, y.Description))
	})
	return out
}

func firstPort(r contract.Rule) int {
	first, _, _ := strings.Cut(r.Port, "-")
	n, _ := strconv.Atoi(first)
	return n
}

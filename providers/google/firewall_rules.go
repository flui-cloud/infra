package google

import (
	"cmp"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// Google has rules, not firewalls. One of Flui is an anchor, which is a rule
// turned off that holds its name and its labels, and a rule for each of its
// own. All of them name one tag, and a server is behind the firewall when it
// carries that tag.
const (
	inward, outward = "INGRESS", "EGRESS"
	anywhere        = "0.0.0.0/0"
	// icmp6 is how Google writes ICMP for the newer addresses.
	icmp6 = "58"
	// shutLast comes after every rule that opens something, and before what
	// Google does when no rule says anything.
	shutLast = 65000
	// ordinary is the priority Google gives a rule that names none.
	ordinary = 1000
	nameEnd  = 12
	maxTag   = maxName - 1 - nameEnd
	maxPeers = 5000
)

// shutName is what the rule that closes the way out is named after.
const shutName = "nothing else goes out"

// aRule is what the name of a rule has after the one of its firewall. No
// firewall is named like that by chance.
var aRule = regexp.MustCompile(`^-[0-9a-f]{12}$`)

// ruled turns Flui's rules into Google's. The name of each comes from what it
// says, so that a rule changed is another rule. With no rule for what goes
// out, everything may go out.
func ruled(anchor *compute.Firewall, rules []contract.Rule) (map[string]*compute.Firewall, error) {
	out := map[string]*compute.Firewall{}
	limited := false
	for i, r := range rules {
		field := "rules[" + strconv.Itoa(i) + "]"
		one, err := translated(field, r)
		if err != nil {
			return nil, err
		}
		limited = limited || one.Direction == outward
		four, six, err := families(field, r.Peers)
		if err != nil {
			return nil, err
		}
		for _, peers := range [][]string{four, six} {
			if len(peers) == 0 {
				continue
			}
			f := aimed(one, peers)
			f.Name = ruleName(anchor, f)
			out[f.Name] = f
		}
	}
	if limited {
		f := &compute.Firewall{Name: anchor.Name + "-" + hash(shutName, nameEnd), Direction: outward, Priority: shutLast, DestinationRanges: []string{anywhere},
			Denied: []*compute.FirewallDenied{{IPProtocol: "all"}}}
		out[f.Name] = f
	}
	for _, f := range out {
		f.Network, f.TargetTags = anchor.Network, []string{anchor.Name}
	}
	return out, nil
}

func ruleName(anchor, f *compute.Firewall) string {
	peers := slices.Sorted(slices.Values(append(slices.Clone(f.SourceRanges), f.DestinationRanges...)))
	return anchor.Name + "-" + hash(strings.Join(append([]string{f.Description, f.Direction, protocolOf(f), portOf(f)}, peers...), "\n"), nameEnd)
}

// aimed is a rule for some addresses.
func aimed(one compute.Firewall, peers []string) *compute.Firewall {
	allowed := *one.Allowed[0]
	if allowed.IPProtocol == "icmp" && strings.Contains(peers[0], ":") {
		allowed.IPProtocol = icmp6
	}
	one.Allowed = []*compute.FirewallAllowed{&allowed}
	if one.Direction == outward {
		one.DestinationRanges = peers
	} else {
		one.SourceRanges = peers
	}
	return &one
}

func translated(field string, r contract.Rule) (compute.Firewall, error) {
	one := compute.Firewall{Description: rested(r.Description), Direction: inward}
	switch r.Direction {
	case "in":
	case "out":
		one.Direction = outward
	default:
		return one, protocol.Invalid(field, "A rule is for what comes in or for what goes out.")
	}
	from, to, err := module.Ports(field, r)
	if err != nil {
		return one, err
	}
	allowed := &compute.FirewallAllowed{IPProtocol: strings.ToLower(r.Protocol)}
	one.Allowed = []*compute.FirewallAllowed{allowed}
	switch allowed.IPProtocol {
	case "tcp", "udp":
		if from == to {
			allowed.Ports = []string{strconv.Itoa(from)}
		} else if from > 0 || to < 65535 {
			allowed.Ports = []string{strconv.Itoa(from) + "-" + strconv.Itoa(to)}
		}
	case "icmp":
	case "any", "all":
		allowed.IPProtocol = "all"
	default:
		return one, protocol.Invalid(field, "This module has no rule for %q.", r.Protocol)
	}
	return one, nil
}

func rested(text string) string {
	return strings.ToValidUTF8(text[:min(len(text), maxText)], "")
}

// families parts the two kinds of address, which Google does not take in one
// rule.
func families(field string, peers []string) (four, six []string, err error) {
	if len(peers) == 0 {
		return nil, nil, protocol.Invalid(field, "The rule does not say for which addresses.")
	}
	all := []netip.Prefix{}
	for _, peer := range peers {
		p, err := module.Addresses(field, peer)
		if err != nil {
			return nil, nil, err
		}
		all = append(all, p)
	}
	slices.SortFunc(all, func(x, y netip.Prefix) int {
		return cmp.Or(x.Addr().Compare(y.Addr()), cmp.Compare(x.Bits(), y.Bits()))
	})
	for _, p := range slices.Compact(all) {
		if p.Addr().Is4() {
			four = append(four, p.String())
		} else {
			six = append(six, p.String())
		}
	}
	if max(len(four), len(six)) > maxPeers {
		return nil, nil, protocol.Invalid(field, "A rule at Google Cloud holds at most %d ranges of addresses.", maxPeers)
	}
	return four, six, nil
}

func protocolOf(f *compute.Firewall) string {
	if len(f.Allowed) == 0 {
		return ""
	}
	return f.Allowed[0].IPProtocol
}

func portOf(f *compute.Firewall) string {
	if len(f.Allowed) == 0 {
		return ""
	}
	return strings.Join(f.Allowed[0].Ports, ",")
}

// anchored says whether a rule is the one that stands for a firewall.
func anchored(f *compute.Firewall) bool {
	_, labels := module.Unmarked(f.Description)
	return f.Disabled && len(labels) > 0
}

// belongs says whether a rule is one of this firewall, even when somebody
// changed it by hand.
func belongs(f, anchor *compute.Firewall) bool {
	end, found := strings.CutPrefix(f.Name, anchor.Name)
	return found && aRule.MatchString(end) && !anchored(f) && path(f.Network) == path(anchor.Network)
}

// spoken puts back in Flui's words what Google keeps, joining what was parted.
func spoken(anchor *compute.Firewall, all []*compute.Firewall) []contract.Rule {
	out := []contract.Rule{}
	for _, f := range all {
		if !belongs(f, anchor) || len(f.Allowed) == 0 || f.Disabled {
			continue
		}
		r := contract.Rule{Description: f.Description, Direction: "in", Protocol: usual(protocolOf(f)), Peers: slices.Clone(f.SourceRanges)}
		if f.Direction == outward {
			r.Direction, r.Peers = "out", slices.Clone(f.DestinationRanges)
		}
		switch r.Protocol {
		case "all":
			r.Protocol = "any"
		case icmp6:
			r.Protocol = "icmp"
		case "tcp", "udp":
			r.Port = cmp.Or(portOf(f), "any")
		}
		same := slices.IndexFunc(out, func(o contract.Rule) bool {
			return o.Description == r.Description && o.Direction == r.Direction && o.Protocol == r.Protocol && o.Port == r.Port
		})
		if same >= 0 {
			out[same].Peers = append(out[same].Peers, r.Peers...)
			continue
		}
		out = append(out, r)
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

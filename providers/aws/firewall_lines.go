package aws

import (
	"cmp"
	"context"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// line is one rule for one range, which is how AWS keeps them.
type line struct {
	out      bool
	protocol string
	from, to int
	peer     string
}

// openOut is the way out AWS gives every new firewall.
var openOut = line{out: true, protocol: "-1", from: -1, to: -1, peer: anywhere}

const allPorts = "0-65535"

var unspeakable = regexp.MustCompile(`[^a-zA-Z0-9. _\-:/()#,@\[\]+=&;{}!$*]`)

// spoken keeps the characters AWS takes in a name or a note.
func spoken(text string) string {
	text = unspeakable.ReplaceAllString(text, " ")
	return strings.TrimSpace(text[:min(len(text), 255)])
}

// lines turns Flui's rules into AWS's. With no rule for what goes out,
// everything may go out.
func lines(rules []contract.Rule) (map[line]string, error) {
	out, outward := map[line]string{}, false
	for i, r := range rules {
		field := "rules[" + strconv.Itoa(i) + "]"
		one, err := what(field, r)
		if err != nil {
			return nil, err
		}
		outward = outward || one.out
		if len(r.Peers) == 0 {
			return nil, protocol.Invalid(field, "The rule does not say for which addresses.")
		}
		for _, peer := range r.Peers {
			l, err := one.with(field, peer)
			if err != nil {
				return nil, err
			}
			out[l] = spoken(r.Description)
		}
	}
	if !outward {
		out[openOut] = ""
	}
	return out, nil
}

// with is the line for one of the rule's peers.
func (l line) with(field, peer string) (line, error) {
	p, err := addresses(field, peer)
	if err != nil {
		return l, err
	}
	l.peer = p.String()
	if p.Addr().Is6() && l.protocol == "icmp" {
		l.protocol = "icmpv6"
	}
	return l, nil
}

// what reads a rule except for whom it is.
func what(field string, r contract.Rule) (line, error) {
	one := line{out: r.Direction == "out", protocol: strings.ToLower(r.Protocol), from: -1, to: -1}
	if r.Direction != "in" && r.Direction != "out" {
		return one, protocol.Invalid(field, "A rule is for what comes in or for what goes out.")
	}
	switch one.protocol {
	case "tcp", "udp":
		var err error
		one.from, one.to, err = ports(field, r.Port)
		return one, err
	case "icmp":
	case "any", "all":
		one.protocol = "-1"
	default:
		return one, protocol.Invalid(field, "AWS has no rule for %q.", r.Protocol)
	}
	return one, nil
}

func ports(field, asked string) (from, to int, err error) {
	if asked == "" || asked == "any" {
		return 0, 65535, nil
	}
	first, last, ranged := strings.Cut(asked, "-")
	if !ranged {
		last = first
	}
	from, bad := strconv.Atoi(first)
	to, worse := strconv.Atoi(last)
	if bad != nil || worse != nil || from < 0 || to > 65535 || from > to {
		return 0, 0, protocol.Invalid(field, "%q is not a port or a range of ports.", asked)
	}
	return from, to, nil
}

func addresses(field, peer string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(peer); err == nil {
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(peer)
	if err != nil {
		return netip.Prefix{}, protocol.Invalid(field, "%q is not a range of addresses.", peer)
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

func linesOf(g aws.Group) map[line]string {
	out := map[line]string{}
	read := func(all []aws.Permission, outward bool) {
		for _, p := range all {
			l := line{out: outward, protocol: p.Protocol, from: -1, to: -1}
			if p.From != nil && p.To != nil {
				l.from, l.to = int(*p.From), int(*p.To)
			}
			for _, r := range p.Peers {
				l.peer = r.Peer
				out[l] = r.Note
			}
		}
	}
	read(g.In, false)
	read(g.Out, true)
	return out
}

// rules puts back together what AWS keeps line by line. The way out that is
// there because nobody asked for one is left out.
func rules(g aws.Group) []contract.Rule {
	all := linesOf(g)
	out := []contract.Rule{}
	keys := []line{}
	outward := 0
	for l := range all {
		keys = append(keys, l)
		if l.out {
			outward++
		}
	}
	if note, there := all[openOut]; there && note == "" && outward == 1 {
		keys = slices.DeleteFunc(keys, func(l line) bool { return l == openOut })
	}
	slices.SortFunc(keys, func(a, b line) int {
		return cmp.Or(cmp.Compare(strconv.FormatBool(a.out), strconv.FormatBool(b.out)), cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to),
			cmp.Compare(a.protocol, b.protocol), cmp.Compare(a.peer, b.peer))
	})
	for _, l := range keys {
		r := l.rule(all[l])
		same := slices.IndexFunc(out, func(o contract.Rule) bool {
			return o.Description == r.Description && o.Direction == r.Direction && o.Protocol == r.Protocol && o.Port == r.Port
		})
		if same < 0 {
			out, same = append(out, r), len(out)
		}
		out[same].Peers = append(out[same].Peers, l.peer)
	}
	return out
}

// rule is the line in Flui's words, without whom it is for.
func (l line) rule(note string) contract.Rule {
	r := contract.Rule{Description: note, Direction: "in", Protocol: l.protocol}
	if l.out {
		r.Direction = "out"
	}
	switch l.protocol {
	case "-1":
		r.Protocol = "any"
	case "icmpv6":
		r.Protocol = "icmp"
	case "tcp", "udp":
		r.Port = strconv.Itoa(l.from)
		if l.to != l.from {
			r.Port += "-" + strconv.Itoa(l.to)
		}
		if r.Port == allPorts {
			r.Port = "any"
		}
	}
	return r
}

// changing is one way to change lines, coming in or going out.
type changing func(ctx context.Context, r aws.EC2Region, group string, out bool, all []types.IpPermission) error

func authorize(ctx context.Context, r aws.EC2Region, group string, out bool, all []types.IpPermission) error {
	if out {
		return aws.Tell(ctx, r.API.AuthorizeSecurityGroupEgress, &ec2.AuthorizeSecurityGroupEgressInput{GroupId: &group, IpPermissions: all})
	}
	return aws.Tell(ctx, r.API.AuthorizeSecurityGroupIngress, &ec2.AuthorizeSecurityGroupIngressInput{GroupId: &group, IpPermissions: all})
}

func revoke(ctx context.Context, r aws.EC2Region, group string, out bool, all []types.IpPermission) error {
	if out {
		return aws.Tell(ctx, r.API.RevokeSecurityGroupEgress, &ec2.RevokeSecurityGroupEgressInput{GroupId: &group, IpPermissions: all})
	}
	return aws.Tell(ctx, r.API.RevokeSecurityGroupIngress, &ec2.RevokeSecurityGroupIngressInput{GroupId: &group, IpPermissions: all})
}

func rename(ctx context.Context, r aws.EC2Region, group string, out bool, all []types.IpPermission) error {
	if out {
		return aws.Tell(ctx, r.API.UpdateSecurityGroupRuleDescriptionsEgress, &ec2.UpdateSecurityGroupRuleDescriptionsEgressInput{GroupId: &group, IpPermissions: all})
	}
	return aws.Tell(ctx, r.API.UpdateSecurityGroupRuleDescriptionsIngress, &ec2.UpdateSecurityGroupRuleDescriptionsIngressInput{GroupId: &group, IpPermissions: all})
}

// change does it to the lines coming in and to those going out, in a call
// each.
func change(ctx context.Context, r aws.EC2Region, group string, do changing, all map[line]string) error {
	for _, out := range []bool{false, true} {
		some := []types.IpPermission{}
		for l, note := range all {
			if l.out == out {
				some = append(some, l.permission(note))
			}
		}
		if len(some) == 0 {
			continue
		}
		if err := do(ctx, r, group, out, some); err != nil {
			return already(err, "InvalidPermission.NotFound")
		}
	}
	return nil
}

func (l line) permission(note string) types.IpPermission {
	p := types.IpPermission{IpProtocol: &l.protocol}
	if l.protocol != "-1" {
		p.FromPort, p.ToPort = new(int32(l.from)), new(int32(l.to))
	}
	var said *string
	if note != "" {
		said = &note
	}
	if strings.Contains(l.peer, ":") {
		p.Ipv6Ranges = []types.Ipv6Range{{CidrIpv6: &l.peer, Description: said}}
	} else {
		p.IpRanges = []types.IpRange{{CidrIp: &l.peer, Description: said}}
	}
	return p
}

// unnamed are lines without their notes, which do not count to take one away.
func unnamed(all map[line]string) map[line]string {
	out := map[line]string{}
	for l := range all {
		out[l] = ""
	}
	return out
}

func without(all, drop map[line]string) map[line]string {
	out := map[line]string{}
	for l, note := range all {
		if _, there := drop[l]; !there {
			out[l] = note
		}
	}
	return out
}

package google

import (
	"cmp"
	"context"
	"net/netip"
	"slices"
	"strings"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// ruling adds what is missing before it takes away what is not wanted: cut
// short in between, the servers can still be reached. It says whether there
// was nothing to do.
func (a account) ruling(ctx context.Context, s *state, anchor *compute.Firewall, rules []contract.Rule) (bool, error) {
	wanted, err := ruled(anchor, rules)
	if err != nil {
		return false, err
	}
	all, err := a.walls(ctx)
	if err != nil {
		return false, err
	}
	have, extra := map[string]*compute.Firewall{}, []*compute.Firewall{}
	for _, f := range all {
		have[f.Name] = f
		if belongs(f, anchor) && wanted[f.Name] == nil {
			extra = append(extra, f)
		}
	}
	changed := false
	for name, want := range wanted {
		did, err := a.ruleOne(ctx, s, anchor, have[name], want)
		if err != nil {
			return false, err
		}
		changed = changed || did
	}
	if changed {
		return false, nil
	}
	for _, f := range extra {
		if err := a.unruling(ctx, s, f); err != nil {
			return false, err
		}
	}
	return len(extra) == 0, nil
}

// ruleOne makes a rule, or puts one back in place that somebody changed by
// hand. It says whether there was something to do.
func (a account) ruleOne(ctx context.Context, s *state, anchor, had, want *compute.Firewall) (bool, error) {
	switch {
	case had == nil:
		err := s.begun(a.Firewalls.Insert(a.project, want).Context(ctx).Do())
		if c := code(err); c == alreadyThere || c == alsoThere {
			return true, nil
		}
		return true, err
	case !belongs(had, anchor):
		return false, protocol.Errorf(protocol.Conflict, "A rule named %q is already there at Google Cloud, and it is not of this firewall.", want.Name)
	case alike(had, want):
		return false, nil
	case s.Asked[want.Name]:
		return false, protocol.Errorf(protocol.Conflict, "Google Cloud keeps the rule %q in another way than Flui asked.", want.Name)
	}
	if s.Asked == nil {
		s.Asked = map[string]bool{}
	}
	s.Asked[want.Name] = true
	return true, s.begun(a.Firewalls.Update(a.project, want.Name, want).Context(ctx).Do())
}

func (a account) unruling(ctx context.Context, s *state, f *compute.Firewall) error {
	return going(s, func() (*compute.Operation, error) {
		return a.Firewalls.Delete(a.project, digits(f.Id)).Context(ctx).Do()
	})
}

// alike compares what two rules do, not how they are written: Google may give
// back in another way what it was given.
func alike(x, y *compute.Firewall) bool {
	return x.Disabled == y.Disabled && x.Direction == y.Direction && cmp.Or(x.Priority, ordinary) == cmp.Or(y.Priority, ordinary) &&
		strings.TrimSpace(x.Description) == strings.TrimSpace(y.Description) &&
		slices.Equal(narrowed(x), narrowed(y)) && slices.Equal(opened(x), opened(y)) &&
		slices.Equal(ranges(x.SourceRanges), ranges(y.SourceRanges)) && slices.Equal(ranges(x.DestinationRanges), ranges(y.DestinationRanges))
}

// narrowed is all that says for whom a rule is, addresses aside.
func narrowed(f *compute.Firewall) []string {
	out := []string{}
	for by, all := range map[string][]string{"tag": f.TargetTags, "from": f.SourceTags, "account": f.TargetServiceAccounts, "from account": f.SourceServiceAccounts} {
		for _, one := range all {
			out = append(out, by+" "+one)
		}
	}
	slices.Sort(out)
	return out
}

func opened(f *compute.Firewall) []string {
	out := []string{}
	add := func(does, protocol string, ports []string) {
		out = append(out, does+" "+usual(protocol)+" "+strings.Join(slices.Sorted(slices.Values(ports)), ","))
	}
	for _, one := range f.Allowed {
		add("allow", one.IPProtocol, one.Ports)
	}
	for _, one := range f.Denied {
		add("deny", one.IPProtocol, one.Ports)
	}
	slices.Sort(out)
	return out
}

func ranges(all []string) []string {
	out := []string{}
	for _, one := range all {
		if p, err := netip.ParsePrefix(one); err == nil {
			one = p.Masked().String()
		}
		out = append(out, one)
	}
	slices.Sort(out)
	return out
}

// usual is a protocol under one name, of the ones Google knows it by.
func usual(protocol string) string {
	protocol = strings.ToLower(protocol)
	switch protocol {
	case "1":
		return "icmp"
	case "6":
		return "tcp"
	case "17":
		return "udp"
	case "ipv6-icmp", "icmpv6":
		return icmp6
	}
	return protocol
}

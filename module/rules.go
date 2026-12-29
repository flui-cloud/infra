package module

import (
	"net/netip"
	"strconv"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// Ports reads the ports of a firewall rule. All of them go from 0 to 65535. A
// rule for every protocol has none: read as if it had, it would open them all.
func Ports(field string, r contract.Rule) (from, to int, err error) {
	asked, kind := r.Port, strings.ToLower(r.Protocol)
	if asked == "" || asked == "any" {
		return 0, 65535, nil
	}
	if asked != "0-65535" && (kind == "any" || kind == "all") {
		return 0, 0, protocol.Invalid(field, "A rule for the port %s has to say for which protocol.", asked)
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

// Addresses reads whom a firewall rule is for: a range, or one address.
func Addresses(field, peer string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(peer); err == nil {
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(peer)
	if err != nil {
		return netip.Prefix{}, protocol.Invalid(field, "%q is not a range of addresses.", peer)
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

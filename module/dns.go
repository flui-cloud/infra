package module

import (
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

var (
	// The id of a record is built with a slash and a colon, and some providers
	// put the name into the path of a request.
	dnsName = regexp.MustCompile(`^[^/?#%:\s]+$`)
	dnsType = regexp.MustCompile(`^[A-Z]+$`)
	strung  = regexp.MustCompile(`^"(\\.|[^"\\])*"(\s+"(\\.|[^"\\])*")*$`)
)

// DNSTarget refuses what cannot be one name and type of a domain.
func DNSTarget(zone, name, kind string) error {
	switch {
	case zone == "":
		return protocol.Invalid("zone", "Say which domain to write to.")
	case !dnsName.MatchString(name) || name == "." || name == "..":
		return protocol.Invalid("name", "This is not the name of a record. The domain itself is written @.")
	case !dnsType.MatchString(kind):
		return protocol.Invalid("type", "This is not a type of record.")
	}
	return nil
}

// DNSRecordID names one value of one name.
func DNSRecordID(name, kind, value string) string { return name + "/" + kind + ":" + value }

// DNSRecordParts reads what DNSRecordID built.
func DNSRecordParts(id string) (name, kind, value string, err error) {
	name, rest, _ := strings.Cut(id, "/")
	kind, value, _ = strings.Cut(rest, ":")
	if name == "" || kind == "" || value == "" {
		err = protocol.Invalid("id", "This is not the id of a record.")
	}
	return name, kind, value, err
}

// DNSValue writes a TXT value as providers keep it: strings in double quotes,
// each of at most 255 bytes. Other types are left as they are.
func DNSValue(kind, value string) string {
	if kind != "TXT" {
		return value
	}
	rest := strings.TrimSpace(value)
	if strung.MatchString(rest) {
		return rest
	}
	chunks := []string{}
	for {
		n := min(len(rest), 255)
		for n < len(rest) && n > 0 && !utf8.RuneStart(rest[n]) {
			n--
		}
		chunks = append(chunks, `"`+strings.ReplaceAll(rest[:n], `"`, `\"`)+`"`)
		if rest = rest[n:]; rest == "" {
			return strings.Join(chunks, " ")
		}
	}
}

var oneString = regexp.MustCompile(`"((?:\\.|[^"\\])*)"`)

// DNSStrings are the parts of a TXT value as DNSValue writes it, without their
// quotes, for a provider that keeps each by itself.
func DNSStrings(value string) []string {
	out := []string{}
	for _, m := range oneString.FindAllStringSubmatch(DNSValue("TXT", value), -1) {
		out = append(out, strings.ReplaceAll(m[1], `\"`, `"`))
	}
	return out
}

// DNSQuoted is the TXT value with these parts.
func DNSQuoted(parts []string) string {
	out := []string{}
	for _, p := range parts {
		out = append(out, `"`+strings.ReplaceAll(p, `"`, `\"`)+`"`)
	}
	return strings.Join(out, " ")
}

// DNSWritten is a value the way most providers give it back: the names in it
// in small letters and up to their last dot.
func DNSWritten(kind, value string) string {
	switch kind {
	case "TXT":
		return DNSValue(kind, value)
	case "CNAME", "NS", "MX", "SRV", "PTR":
		return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(value), ".")) + "."
	case "A", "AAAA":
		if a, err := netip.ParseAddr(value); err == nil {
			return a.String()
		}
	}
	return value
}

// DNSHeld finds a value among the ones kept, as it is kept. A TXT value may be
// given bare, and a name without its last dot.
func DNSHeld(kept []string, kind, value string) (string, bool) {
	if slices.Contains(kept, value) {
		return value, true
	}
	want := DNSWritten(kind, value)
	if at := slices.IndexFunc(kept, func(v string) bool { return DNSWritten(kind, v) == want }); at >= 0 {
		return kept[at], true
	}
	return "", false
}

// DNSValues are the values a name should hold, in one order and once each.
func DNSValues(p contract.SetDNSParams) ([]string, error) {
	values := []string{}
	for _, v := range p.Values {
		if strings.TrimSpace(v) == "" {
			return nil, protocol.Invalid("values", "A value cannot be empty.")
		}
		values = append(values, DNSValue(p.Type, v))
	}
	slices.Sort(values)
	if values = slices.Compact(values); len(values) == 0 {
		return nil, protocol.Invalid("values", "Say at least one value for %s. To remove a name, delete its records.", p.Name)
	}
	return values, nil
}

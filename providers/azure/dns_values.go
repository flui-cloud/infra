package azure

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/dns/armdns"

	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// valuesOf writes what Azure keeps in a shape for each type as other providers
// write it: in one line.
func valuesOf(kind string, p *armdns.RecordSetProperties) []string {
	out := []string{}
	for _, r := range p.ARecords {
		out = append(out, value(r.IPv4Address))
	}
	for _, r := range p.AaaaRecords {
		out = append(out, value(r.IPv6Address))
	}
	if p.CnameRecord != nil {
		out = append(out, value(p.CnameRecord.Cname))
	}
	for _, r := range p.NsRecords {
		out = append(out, value(r.Nsdname))
	}
	for _, r := range p.PtrRecords {
		out = append(out, value(r.Ptrdname))
	}
	for _, r := range p.MxRecords {
		out = append(out, fmt.Sprintf("%d %s", value(r.Preference), value(r.Exchange)))
	}
	for _, r := range p.SrvRecords {
		out = append(out, fmt.Sprintf("%d %d %d %s", value(r.Priority), value(r.Weight), value(r.Port), value(r.Target)))
	}
	for _, r := range p.CaaRecords {
		out = append(out, fmt.Sprintf("%d %s %q", value(r.Flags), value(r.Tag), value(r.Value)))
	}
	for _, r := range p.TxtRecords {
		parts := []string{}
		for _, one := range r.Value {
			parts = append(parts, value(one))
		}
		out = append(out, module.DNSQuoted(parts))
	}
	for i, v := range out {
		out[i] = module.DNSWritten(kind, v)
	}
	return out
}

// numbered cuts a value into its first numbers and the rest.
func numbered(v string, n int) ([]int32, string, bool) {
	parts := strings.Fields(v)
	if len(parts) != n+1 {
		return nil, "", false
	}
	out := []int32{}
	for _, one := range parts[:n] {
		number, err := strconv.ParseUint(one, 10, 16)
		if err != nil {
			return nil, "", false
		}
		out = append(out, int32(number))
	}
	return out, strings.TrimSuffix(parts[n], "."), true
}

// recordsOf is the other way round.
func recordsOf(kind string, values []string) (*armdns.RecordSetProperties, error) {
	p := &armdns.RecordSetProperties{}
	shape := func(example string) error {
		return protocol.Invalid("value", "A value of type %s is written like this: %s", kind, example)
	}
	for _, v := range values {
		switch bare := strings.TrimSuffix(v, "."); kind {
		case "A":
			p.ARecords = append(p.ARecords, &armdns.ARecord{IPv4Address: &v})
		case "AAAA":
			p.AaaaRecords = append(p.AaaaRecords, &armdns.AaaaRecord{IPv6Address: &v})
		case "CNAME":
			if len(values) > 1 {
				return nil, protocol.Invalid("values", "A CNAME has one value only.")
			}
			p.CnameRecord = &armdns.CnameRecord{Cname: &bare}
		case "NS":
			p.NsRecords = append(p.NsRecords, &armdns.NsRecord{Nsdname: &bare})
		case "PTR":
			p.PtrRecords = append(p.PtrRecords, &armdns.PtrRecord{Ptrdname: &bare})
		case "MX":
			n, host, ok := numbered(v, 1)
			if !ok {
				return nil, shape("10 mail.example.com")
			}
			p.MxRecords = append(p.MxRecords, &armdns.MxRecord{Preference: &n[0], Exchange: &host})
		case "SRV":
			n, host, ok := numbered(v, 3)
			if !ok {
				return nil, shape("10 5 5060 sip.example.com")
			}
			p.SrvRecords = append(p.SrvRecords, &armdns.SrvRecord{Priority: &n[0], Weight: &n[1], Port: &n[2], Target: &host})
		case "CAA":
			parts := strings.SplitN(v, " ", 3)
			flags, err := strconv.ParseUint(parts[0], 10, 8)
			if err != nil || len(parts) < 3 {
				return nil, shape(`0 issue "letsencrypt.org"`)
			}
			p.CaaRecords = append(p.CaaRecords, &armdns.CaaRecord{Flags: new(int32(flags)), Tag: &parts[1], Value: new(strings.Trim(parts[2], `"`))})
		case "TXT":
			text := &armdns.TxtRecord{}
			for _, one := range module.DNSStrings(v) {
				text.Value = append(text.Value, &one)
			}
			p.TxtRecords = append(p.TxtRecords, text)
		default:
			return nil, protocol.Invalid("type", "Flui does not write records of type %s in Azure DNS.", kind)
		}
	}
	return p, nil
}

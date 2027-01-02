package aws

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/flui-cloud/infra/module"
)

// Domain is a public one kept in Route 53.
type Domain struct {
	ID, Name string
	Sets     int
}

// RecordSet is one name and type of a domain. Elsewhere says that Route 53
// decides the answer itself, by an alias or a routing rule.
type RecordSet struct {
	Name, Type string
	TTL        int64
	Values     []string
	Elsewhere  bool
}

// Route53 is the DNS of one account.
type Route53 struct{ api *route53.Client }

func (c Client) Route53() Route53 { return Route53{route53.NewFromConfig(c.config(global))} }

// patiently makes one call that only reads. Route 53 answers five a second for
// the whole account.
func patiently[O any](ctx context.Context, read func() (*O, error)) (*O, error) {
	return module.Patiently(ctx, func() (*O, error) {
		out, err := read()
		if err != nil {
			return nil, refusal(ctx, err)
		}
		return out, nil
	})
}

// Domains are the public ones, all of them or the ones of this name.
func (r Route53) Domains(ctx context.Context, name string) ([]Domain, error) {
	out := []Domain{}
	if name != "" {
		found, err := patiently(ctx, func() (*route53.ListHostedZonesByNameOutput, error) {
			return r.api.ListHostedZonesByName(ctx, &route53.ListHostedZonesByNameInput{DNSName: &name})
		})
		if err != nil {
			return nil, err
		}
		for _, z := range public(found.HostedZones) {
			if z.Name == plainName(name) {
				out = append(out, z)
			}
		}
		return out, nil
	}
	for p := route53.NewListHostedZonesPaginator(r.api, &route53.ListHostedZonesInput{}); p.HasMorePages(); {
		page, err := patiently(ctx, func() (*route53.ListHostedZonesOutput, error) { return p.NextPage(ctx) })
		if err != nil {
			return nil, err
		}
		out = append(out, public(page.HostedZones)...)
	}
	return out, nil
}

func public(found []types.HostedZone) []Domain {
	out := []Domain{}
	for _, z := range found {
		if z.Config == nil || !z.Config.PrivateZone {
			out = append(out, Domain{ID: strings.TrimPrefix(sdk.ToString(z.Id), "/hostedzone/"), Name: plainName(sdk.ToString(z.Name)), Sets: int(sdk.ToInt64(z.ResourceRecordSetCount))})
		}
	}
	return out
}

// Sets are the records of a domain. Both name, written in full, and kind can
// be empty; Route 53 keeps them in order, so reading stops after the name.
func (r Route53) Sets(ctx context.Context, zone, name, kind string) ([]RecordSet, error) {
	in := &route53.ListResourceRecordSetsInput{HostedZoneId: &zone}
	if name != "" {
		in.StartRecordName = &name
		if kind != "" {
			in.StartRecordType = types.RRType(kind)
		}
	}
	out := []RecordSet{}
	for p := route53.NewListResourceRecordSetsPaginator(r.api, in); p.HasMorePages(); {
		page, err := patiently(ctx, func() (*route53.ListResourceRecordSetsOutput, error) { return p.NextPage(ctx) })
		if err != nil {
			return nil, err
		}
		for _, s := range page.ResourceRecordSets {
			one := recordSet(s)
			if name != "" && one.Name != plainName(name) {
				return out, nil
			}
			if kind == "" || one.Type == kind {
				out = append(out, one)
			}
		}
	}
	return out, nil
}

func recordSet(s types.ResourceRecordSet) RecordSet {
	out := RecordSet{Name: plainName(sdk.ToString(s.Name)), Type: string(s.Type), TTL: sdk.ToInt64(s.TTL), Elsewhere: s.AliasTarget != nil || s.SetIdentifier != nil}
	for _, r := range s.ResourceRecords {
		out.Values = append(out.Values, sdk.ToString(r.Value))
	}
	if s.AliasTarget != nil {
		out.Values = append(out.Values, sdk.ToString(s.AliasTarget.DNSName))
	}
	return out
}

// Replace puts a set in the place of another, both or nothing. Either can be
// nil. It is refused when the old one is not exactly as given, so that what
// somebody else wrote meanwhile is never lost.
func (r Route53) Replace(ctx context.Context, zone string, before, after *RecordSet) error {
	changes := []types.Change{}
	for _, c := range []struct {
		do  types.ChangeAction
		set *RecordSet
	}{{types.ChangeActionDelete, before}, {types.ChangeActionCreate, after}} {
		if c.set == nil {
			continue
		}
		s := types.ResourceRecordSet{Name: &c.set.Name, Type: types.RRType(c.set.Type), TTL: &c.set.TTL}
		for _, v := range c.set.Values {
			s.ResourceRecords = append(s.ResourceRecords, types.ResourceRecord{Value: &v})
		}
		changes = append(changes, types.Change{Action: c.do, ResourceRecordSet: &s})
	}
	return Tell(ctx, r.api.ChangeResourceRecordSets, &route53.ChangeResourceRecordSetsInput{HostedZoneId: &zone, ChangeBatch: &types.ChangeBatch{Changes: changes}})
}

// batched is why Route 53 refused a change, which it says apart.
func batched(err error) string {
	var refused *types.InvalidChangeBatch
	if errors.As(err, &refused) {
		return strings.Join(refused.Messages, " ")
	}
	return ""
}

var octal = regexp.MustCompile(`\\[0-7]{3}`)

// plainName reads a name as Route 53 writes it: *.example.com. is \052.example.com.
func plainName(name string) string {
	name = octal.ReplaceAllStringFunc(name, func(code string) string {
		n, err := strconv.ParseUint(code[1:], 8, 8)
		if err != nil {
			return code
		}
		return string([]byte{byte(n)})
	})
	return strings.ToLower(strings.TrimSuffix(name, "."))
}

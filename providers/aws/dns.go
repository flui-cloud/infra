package aws

import (
	"context"
	_ "embed"
	"errors"
	"strings"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

//go:embed dns_guide.json
var dnsGuide []byte

const defaultTTL = 300

func dns() *contract.DNSRules {
	form := contract.ConnectionForm{Kind: "access_key", Guide: module.Guide(dnsGuide), Fields: []contract.ConnectionField{
		{Key: "accessKeyId", Label: "Access key ID", ProviderLabel: "AWS_ACCESS_KEY_ID", Hint: "AWS console → IAM → Users → flui-dns → Security credentials",
			Required: true, Format: contract.FormatText, SavedAs: "accessKey"},
		{Key: "secretAccessKey", Label: "Secret access key", ProviderLabel: "AWS_SECRET_ACCESS_KEY", Hint: "Shown once, when the access key was created",
			Secret: true, Required: true, Format: contract.FormatText, SavedAs: "secretKey"},
	}}
	return &contract.DNSRules{Name: "Amazon Route 53", Connection: &form, SettlesIn: 20}
}

func listZones(ctx context.Context, c *protocol.Connection, _ module.None) (contract.DNSZonesResult, error) {
	out := contract.DNSZonesResult{Zones: []contract.DNSZone{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	zones, err := a.Route53().Domains(ctx, "")
	for _, z := range zones {
		out.Zones = append(out.Zones, contract.DNSZone{Ref: contract.Ref{ID: z.ID}, Name: z.Name, TTL: defaultTTL, Records: z.Sets, Status: "ok"})
	}
	return out, err
}

// domain is one public domain of this account.
type domain struct {
	dns  aws.Route53
	id   string
	name string
}

func openDomain(ctx context.Context, c *protocol.Connection, name string) (module.DNSKeeper, error) {
	a, err := open(c)
	if err != nil {
		return nil, err
	}
	d := domain{dns: a.Route53(), name: name}
	found, err := d.dns.Domains(ctx, name)
	switch {
	case err != nil:
		return nil, err
	case len(found) == 0:
		return nil, protocol.Errorf(protocol.NotFound, "Route 53 has no public domain %s in this account.", name)
	case len(found) > 1:
		return nil, protocol.Errorf(protocol.Conflict, "Route 53 holds the domain %s more than once. Delete the hosted zone that is not in use.", name)
	}
	d.id = found[0].ID
	return d, nil
}

func (d domain) full(name string) string {
	if name == "@" {
		return d.name
	}
	return name + "." + d.name
}

func (d domain) shown(s aws.RecordSet) module.DNSSet {
	name := "@"
	if s.Name != d.name {
		name = strings.TrimSuffix(s.Name, "."+d.name)
	}
	return module.DNSSet{Name: name, Type: s.Type, Values: s.Values, TTL: int(s.TTL)}
}

func (d domain) Sets(ctx context.Context, name, kind string) ([]module.DNSSet, error) {
	if name != "" {
		name = d.full(name)
	}
	found, err := d.dns.Sets(ctx, d.id, name, kind)
	out := []module.DNSSet{}
	for _, s := range found {
		out = append(out, d.shown(s))
	}
	return out, err
}

func (d domain) Change(ctx context.Context, name, kind string, next func(module.DNSSet) module.DNSSet) (module.DNSSet, error) {
	var held aws.RecordSet
	read := func() (module.DNSSet, error) {
		var err error
		held, err = d.read(ctx, name, kind)
		return d.shown(held), err
	}
	return module.SwapDNS(ctx, pace/20, next, read, func(after module.DNSSet) (bool, error) {
		if held.Elsewhere {
			return false, protocol.Errorf(protocol.Conflict, "Route 53 answers %s with an alias or a routing rule, which Flui leaves alone. Remove it in the AWS console first.", held.Name)
		}
		var before, made *aws.RecordSet
		if len(held.Values) > 0 {
			before = &held
		}
		if len(after.Values) > 0 {
			made = &aws.RecordSet{Name: held.Name, Type: kind, Values: after.Values, TTL: int64(after.TTL)}
		}
		err := d.dns.Replace(ctx, d.id, before, made)
		return err != nil && d.overtaken(ctx, err, name, d.shown(held)), err
	})
}

// overtaken says whether another writer is why a change was refused.
func (d domain) overtaken(ctx context.Context, err error, name string, was module.DNSSet) bool {
	var e *protocol.Error
	if !errors.As(err, &e) || e.Provider == nil {
		return false
	}
	switch e.Provider.Code {
	case "PriorRequestNotComplete":
		return true
	case "InvalidChangeBatch":
		now, err := d.read(ctx, name, was.Type)
		return err == nil && !was.Same(d.shown(now))
	}
	return false
}

// read answers a set without values for a name that holds nothing.
func (d domain) read(ctx context.Context, name, kind string) (aws.RecordSet, error) {
	sets, err := d.dns.Sets(ctx, d.id, d.full(name), kind)
	if err != nil || len(sets) == 0 {
		return aws.RecordSet{Name: d.full(name), Type: kind}, err
	}
	return sets[0], nil
}

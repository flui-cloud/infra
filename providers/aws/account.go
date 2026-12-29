// Package aws is the Amazon Web Services module: EC2 for servers, networks,
// firewalls and volumes, IAM for the keys of object storage.
package aws

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
	"github.com/flui-cloud/infra/steps"
)

const (
	version = "0.1.0"
	// home answers for the whole account: which regions it has.
	home     = "us-east-1"
	patient  = 15 * time.Minute
	mainRole = "main"
	// madeTag is when Flui made something EC2 keeps no date for.
	madeTag = "flui-created"
	nameTag = "Name"
	// serverTag is, on a fixed address, the server it was made for.
	serverTag = "flui-server"
	// hiddenTag marks a server made without a public address.
	hiddenTag = "flui-no-address"
)

// The tests build the module with shorter ones.
var (
	paceText   = "3s"
	settleText = "60s"
	trustText  = "12s"

	pace   = duration(paceText)
	settle = duration(settleText)
	// trust is how long IAM takes to accept a user and its rules everywhere.
	trust = duration(trustText)
)

func duration(text string) time.Duration {
	d, err := time.ParseDuration(text)
	if err != nil {
		panic(err)
	}
	return d
}

// account is one connection to AWS.
type account struct{ aws.Client }

func open(c *protocol.Connection) (account, error) {
	var a account
	if c == nil || strings.TrimSpace(c.Settings["accessKeyId"]) == "" {
		return a, protocol.Invalid("accessKeyId", "The access key ID is missing.")
	}
	if strings.TrimSpace(c.Secrets["secretAccessKey"]) == "" {
		return a, protocol.Invalid("secretAccessKey", "The secret access key is missing.")
	}
	address := c.Settings["address"]
	if address != "" && !rest.Private(address) {
		return a, protocol.Invalid("address", "The address must start with https.")
	}
	a.Client = aws.Client{Address: strings.TrimRight(address, "/"),
		Key: aws.Key{ID: strings.TrimSpace(c.Settings["accessKeyId"]), Secret: strings.TrimSpace(c.Secrets["secretAccessKey"])}}
	return a, nil
}

func (a account) in(region string) aws.EC2Region {
	return aws.EC2Region{Client: a.Client, Name: region}
}

// remembered keeps an answer that changes rarely. The process ends on its own
// when nobody uses it, so this never gets old.
type remembered[T any] struct {
	mu    sync.Mutex
	kept  map[string]T
	until map[string]time.Time
}

func (r *remembered[T]) get(key string, life time.Duration, ask func() (T, error)) (T, error) {
	r.mu.Lock()
	value, known := r.kept[key]
	fresh := time.Now().Before(r.until[key])
	r.mu.Unlock()
	if known && fresh {
		return value, nil
	}
	value, err := ask()
	if err != nil {
		return value, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.kept == nil {
		r.kept, r.until = map[string]T{}, map[string]time.Time{}
	}
	r.kept[key], r.until[key] = value, time.Now().Add(life)
	return value, nil
}

// opened is a region this account can use, with its zones.
type opened struct {
	name  string
	zones []string
}

var openRegions remembered[[]opened]

// who tells two connections apart without keeping their secret.
func (a account) who() string { return hash(a.Address+"\n"+a.Key.ID+"\n"+a.Key.Secret, 32) }

// opened are the regions turned on for this account. A company can forbid some
// of them to everybody in it: nothing of Flui can be there, so they are left
// out instead of failing every list.
func (a account) opened(ctx context.Context) ([]opened, error) {
	return openRegions.get(a.who(), 10*time.Minute, func() ([]opened, error) {
		found, err := a.in(home).Regions(ctx)
		if err != nil {
			return nil, err
		}
		names := []string{}
		for _, r := range found {
			names = append(names, r.Name)
		}
		slices.Sort(names)
		var refused error
		var mu sync.Mutex
		all, err := module.Everywhere(ctx, names, func(ctx context.Context, region string) (opened, error) {
			out, err := a.open(ctx, region)
			if protocol.Is(err, protocol.PermissionDenied) {
				mu.Lock()
				defer mu.Unlock()
				refused = err
				return opened{}, nil
			}
			return out, err
		})
		all = slices.DeleteFunc(all, func(o opened) bool { return o.name == "" })
		if err == nil && len(all) == 0 {
			err = refused
		}
		return all, err
	})
}

func (a account) open(ctx context.Context, region string) (opened, error) {
	zones, err := a.in(region).Zones(ctx)
	out := opened{name: region}
	for _, z := range zones {
		if z.Kind == "availability-zone" && z.State == "available" {
			out.zones = append(out.zones, z.Name)
		}
	}
	slices.Sort(out.zones)
	return out, err
}

func (a account) regions(ctx context.Context) ([]string, error) {
	all, err := a.opened(ctx)
	names := make([]string, 0, len(all))
	for _, o := range all {
		names = append(names, o.name)
	}
	return names, err
}

// zones are the ones of a region already known to be open.
func (a account) zones(ctx context.Context, region string) ([]string, error) {
	all, err := a.opened(ctx)
	for _, o := range all {
		if o.name == region {
			return o.zones, err
		}
	}
	return nil, err
}

func hash(text string, n int) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:n]
}

// aZone matches a zone, which is its region and a letter.
var aZone = regexp.MustCompile(`^([a-z]+(?:-[a-z]+)+-\d+)[a-z]$`)

func regionOf(place string) string {
	place = strings.ToLower(strings.TrimSpace(place))
	if m := aZone.FindStringSubmatch(place); m != nil {
		return m[1]
	}
	return place
}

func zoneOf(place string) string {
	if place = strings.ToLower(strings.TrimSpace(place)); aZone.MatchString(place) {
		return place
	}
	return ""
}

// resolve reads a location, which is a region or one of its zones.
func (a account) resolve(ctx context.Context, field, place string) (aws.EC2Region, string, error) {
	region := regionOf(place)
	known, err := a.regions(ctx)
	if err != nil {
		return aws.EC2Region{}, "", err
	}
	if !slices.Contains(known, region) {
		return aws.EC2Region{}, "", protocol.Invalid(field, "%q is not a region this AWS account can use. Turn it on in the AWS console, or choose another.", place)
	}
	return a.in(region), zoneOf(place), nil
}

// where looks for one thing by its id, in its region when that is known.
func where[T any](ctx context.Context, a account, ref contract.Ref, get func(ctx context.Context, r aws.EC2Region, id string) (T, error)) (T, aws.EC2Region, error) {
	place, id := module.Split(ref)
	known, err := a.regions(ctx)
	if err != nil {
		var none T
		return none, aws.EC2Region{}, err
	}
	found, region, err := module.Locate(ctx, module.Search(known, regionOf(place)), func(ctx context.Context, region string) (T, error) {
		return get(ctx, a.in(region), id)
	})
	return found, a.in(region), err
}

func missing(what string) error {
	return protocol.Errorf(protocol.NotFound, "There is no %s with that id at AWS.", what)
}

func taken(name string) error {
	return protocol.Errorf(protocol.Conflict, "Something named %q is already there at AWS.", name)
}

func tooSlow(message string) *protocol.Error {
	return protocol.Errorf(protocol.Unavailable, "%s", message)
}

func waiting(progress, overdue string) steps.Next {
	return steps.Wait(pace, patient, progress, tooSlow(overdue))
}

// code is what AWS itself called a failure.
func code(err error) string {
	var e *protocol.Error
	if errors.As(err, &e) && e.Provider != nil {
		return e.Provider.Code
	}
	return ""
}

// already drops the refusal of something that is as asked.
func already(err error, codes ...string) error {
	if err != nil && slices.Contains(codes, code(err)) {
		return nil
	}
	return err
}

// early turns "not found" into a wait while a new resource may not be shown
// in every part of AWS yet.
func early[P, S any](op *steps.Op[P, S], next steps.Next, err error, made ...*contract.Resource) (steps.Next, error) {
	if protocol.Is(err, protocol.NotFound) {
		for _, r := range made {
			if r != nil && op.Young(r, settle) {
				return waiting("Waiting for AWS to show what was made", "AWS did not show what was made in time."), nil
			}
		}
	}
	return next, err
}

// mine are the labels that find what this operation made in a role.
func mine[P, S any](op *steps.Op[P, S], role string) map[string]string {
	return map[string]string{contract.LabelInstallation: op.Installation, contract.LabelKey: op.Key, contract.LabelRole: role}
}

// tag writes the labels of something being made. dated adds when: never for
// what is made with a token, because AWS wants every try to be identical.
func tag(p url.Values, kind, name string, labels contract.Labels, dated bool) {
	p.Set("TagSpecification.1.ResourceType", kind)
	tags := map[string]string{nameTag: name}
	for k, v := range labels {
		tags[k] = v
	}
	if dated {
		tags[madeTag] = time.Now().UTC().Format(time.RFC3339)
	}
	keys := []string{}
	for k := range tags {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for i, k := range keys {
		at := "TagSpecification.1.Tag." + strconv.Itoa(i+1)
		p.Set(at+".Key", k)
		p.Set(at+".Value", tags[k])
	}
}

// labels are the tags without the ones Flui keeps for itself.
func labels(t aws.Tags) contract.Labels {
	out := contract.Labels(t.Map())
	delete(out, nameTag)
	delete(out, madeTag)
	delete(out, hiddenTag)
	return out
}

func resource(kind contract.ResourceType, id, region string, t aws.Tags, made time.Time) *contract.Resource {
	tags := t.Map()
	if made.IsZero() {
		made, _ = time.Parse(time.RFC3339, tags[madeTag])
	}
	return &contract.Resource{Ref: contract.Ref{ID: id, Location: region}, Type: kind, Name: tags[nameTag],
		Role: tags[contract.LabelRole], Key: tags[contract.LabelKey], CreatedAt: made}
}

type none struct{}

type action[P, S any] func(ctx context.Context, a account, op *steps.Op[P, S]) (steps.Next, error)

func flow[P, S any](first string, all map[string]action[P, S]) protocol.Handler {
	named := make(map[string]steps.Step[P, S], len(all))
	for name, do := range all {
		named[name] = func(ctx context.Context, op *steps.Op[P, S]) (steps.Next, error) {
			a, err := open(op.Connection)
			if err != nil {
				return steps.Next{}, err
			}
			return do(ctx, a, op)
		}
	}
	return steps.Flow[P, S]{Version: version, Format: 1, First: first, Steps: named}.Handle
}

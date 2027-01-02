// Package vultr is the Vultr module.
package vultr

import (
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
	"github.com/flui-cloud/infra/steps"
)

const (
	version     = "0.3.0"
	mainRole    = "main"
	initialUser = "root"
	patient     = 10 * time.Minute
)

// The tests build the module with shorter ones.
var (
	paceText   = "3s"
	settleText = "60s"

	pace   = duration(paceText)
	settle = duration(settleText)
)

func duration(text string) time.Duration {
	d, err := time.ParseDuration(text)
	if err != nil {
		panic(err)
	}
	return d
}

//go:embed logo.svg
var logo []byte

//go:embed guide.json
var guide []byte

// Module is the whole provider.
func Module() module.Module {
	methods := map[string]protocol.Handler{
		"dns.zones":          module.Answer(listZones),
		"connection.check":   module.Answer(check),
		"catalogue.machines": module.Answer(machines),
		"catalogue.prices":   module.Answer(otherPrices),
		"servers.list":       module.Answer(listServers),
		"servers.get":        module.Answer(getServer),
		"servers.create":     createServer,
		"servers.delete":     deleteServer,
		"servers.power":      power,
		"sshKeys.list":       module.Answer(listKeys),
		"sshKeys.ensure":     module.Answer(ensureKey),
		"sshKeys.delete":     module.Answer(deleteKey),
		"networks.list":      module.Answer(listNetworks),
		"networks.get":       module.Answer(getNetwork),
		"networks.create":    createNetwork,
		"networks.delete":    deleteNetwork,
		"firewalls.list":     module.Answer(listFirewalls),
		"firewalls.get":      module.Answer(getFirewall),
		"firewalls.create":   createFirewall,
		"firewalls.setRules": setRules,
		"firewalls.attach":   guard(true),
		"firewalls.detach":   guard(false),
		"firewalls.delete":   deleteFirewall,
		"volumes.list":       module.Answer(listVolumes),
		"volumes.get":        module.Answer(getVolume),
		"volumes.expand":     expandVolume,
		"volumes.detach":     detachVolume,
		"volumes.delete":     deleteVolume,
		"console.url":        module.Answer(consoleURL),
		"usage.traffic":      module.Answer(traffic),
		"resources.find":     module.Answer(findResources),
		"resources.delete":   deleteResources,
	}
	maps.Copy(methods, module.DNSMethods(openDomain, defaultTTL))
	return module.New(descriptor(), methods)
}

func descriptor() contract.Descriptor {
	d := contract.Descriptor{
		ID: "vultr", Name: "Vultr", Version: version,
		Description: "Cloud servers in more than thirty cities, billed by the hour.",
		Logo:        contract.Logo{Type: "image/svg+xml", Data: base64.StdEncoding.EncodeToString(logo)},
		Links: contract.Links{Website: "https://www.vultr.com/", Documentation: "https://docs.vultr.com/",
			Credentials: "https://docs.vultr.com/platform/api", Pricing: "https://www.vultr.com/pricing/", Support: "https://docs.vultr.com/support",
			DNSDelegation: "https://docs.vultr.com/products/network/dns/point-to-vultr-name-servers"},
		Connection: contract.ConnectionForm{Kind: "token", Guide: module.Guide(guide), Fields: []contract.ConnectionField{
			{Key: "token", Label: "API key", ProviderLabel: "API Key", Hint: "Vultr console → your name → Manage User → API Access. Allow the address Flui calls from.",
				Secret: true, Required: true, Format: contract.FormatText, SavedAs: "apiKey"},
		}},
		Machines: contract.MachineRules{Catalogue: "list", Architectures: []contract.Architecture{contract.X86}, LiveAvailability: true},
		Servers: &contract.ServerRules{
			Bootstrap:   contract.BootstrapRules{Method: "user_data", MaxBytes: maxScript, Encoding: "plain"},
			InitialUser: initialUser, Images: []contract.Image{{OS: "ubuntu", Version: "24.04"}, {OS: "ubuntu", Version: "22.04"}},
			PublicAddress: "after_running", AddressSurvivesStop: true, AddressChoices: []contract.PublicAddress{}, Stop: true, StopCutsPower: true,
		},
		Networks: &contract.NetworkRules{Scope: "regional", Zones: []contract.NetworkZone{}, Required: true,
			Range: contract.PrefixRange{Min: widest, Max: narrowest}, SubnetRange: contract.PrefixRange{Min: widest, Max: narrowest}, Attach: "at_create"},
		Firewall: contract.FirewallRules{Backend: "managed", AllowlistSSH: true, BelongsTo: "account", Attach: "at_create"},
		Volumes:  &contract.VolumeRules{Independent: true, ZoneBound: true, OnlineExpand: true, MinGb: 10, StepGb: 1},
		Billing:  &contract.BillingRules{Currency: "USD", Cycle: "hourly", StoppedServersBilled: true, MonthlyCap: true},
		DNS:      dns(),
	}
	for i := range places {
		p := &places[i]
		d.Locations = append(d.Locations, contract.KnownLocation{ID: p.id, Zone: p.id, Region: p.id, Name: p.city,
			Country: p.country, CountryCode: p.code, Latitude: &p.lat, Longitude: &p.lon})
	}
	return d
}

func hash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:12])
}

// who is the organization the key belongs to. A user can be in several, and
// Vultr does not say for which of them the key was made.
func (a account) who(ctx context.Context) (contract.Account, error) {
	out := contract.Account{Fingerprint: "vultr:" + hash("flui-provider-vultr\x00"+a.token), FromCredential: true, Kind: contract.AccountUnknown}
	all, err := every(ctx, a.Organization.ListOrganizations)
	if protocol.Is(err, protocol.PermissionDenied) {
		return out, nil
	}
	if err == nil && len(all) == 1 && all[0].ID != "" {
		out.Fingerprint, out.Label, out.FromCredential = "vultr:"+all[0].ID, all[0].Name, false
	}
	return out, err
}

// needs are the methods a key cannot use without a permission of its user.
var needs = []struct {
	permission string
	methods    []string
}{
	{"provisioning", []string{"servers.create"}},
	{"subscriptions", []string{"servers.delete", "servers.power", "networks.create", "volumes.expand", "volumes.delete"}},
	{"firewall", []string{"firewalls.create", "firewalls.setRules", "firewalls.delete"}},
}

func check(ctx context.Context, c *protocol.Connection, _ module.None) (contract.ConnectionReport, error) {
	out := contract.ConnectionReport{Unavailable: []contract.MissingMethod{}, Locations: []contract.Location{}, Limits: []contract.Limit{}, Warnings: []contract.Warning{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	out.Hosts = rest.Hosts(cmp.Or(c.Settings["address"], "https://api.vultr.com"))
	user, err := asked(ctx, func(ctx context.Context) (*govultr.Account, *http.Response, error) { return a.Account.Get(ctx) })
	if err != nil {
		return out, err
	}
	if out.Account, err = a.who(ctx); err != nil {
		return out, err
	}
	for _, n := range needs {
		if slices.Contains(user.ACL, n.permission) || slices.Contains(user.ACL, "root") {
			continue
		}
		for _, m := range n.methods {
			out.Unavailable = append(out.Unavailable, contract.MissingMethod{Method: m, Reason: "The user of this API key needs the permission \"" + n.permission + "\" in Vultr."})
		}
	}
	regions, err := every(ctx, a.Region.List)
	for _, r := range regions {
		l := contract.Location{ID: r.ID, Name: r.City, Zone: r.ID, Region: r.ID, Country: r.Country, CountryCode: r.Country, Available: true}
		if p := placed(r.ID); p != nil {
			l.Country, l.Latitude, l.Longitude = p.country, &p.lat, &p.lon
		}
		out.Locations = append(out.Locations, l)
	}
	return out, err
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

func waiting(progress, overdue string) steps.Next {
	return steps.Wait(pace, patient, progress, protocol.Errorf(protocol.Unavailable, "%s", overdue))
}

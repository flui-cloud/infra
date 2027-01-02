// Package hetzner is the Hetzner Cloud module. It writes DNS records and reads
// everything else: that is compared with what Flui does today before it is
// trusted to make anything.
package hetzner

import (
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

const version = "0.2.0"

//go:embed logo.svg
var logo []byte

//go:embed models_guide.json
var modelsGuide []byte

//go:embed guide.json
var guide []byte

// Module is the whole provider.
func Module() module.Module {
	return module.New(descriptor(), map[string]protocol.Handler{
		"connection.check":        module.Answer(check),
		"catalogue.machines":      module.Answer(machines),
		"catalogue.prices":        module.Answer(otherPrices),
		"servers.list":            module.Answer(listServers),
		"servers.get":             module.Answer(getServer),
		"sshKeys.list":            module.Answer(listKeys),
		"networks.list":           module.Answer(listNetworks),
		"networks.get":            module.Answer(getNetwork),
		"firewalls.list":          module.Answer(listFirewalls),
		"firewalls.get":           module.Answer(getFirewall),
		"volumes.list":            module.Answer(listVolumes),
		"volumes.get":             module.Answer(getVolume),
		"dns.zones":               module.Answer(listZones),
		"dns.records":             module.Answer(listRecords),
		"dns.set":                 module.Answer(setRecords),
		"dns.create":              module.Answer(createRecord),
		"dns.update":              module.Answer(updateRecord),
		"dns.delete":              module.Answer(deleteRecord),
		"objectStorage.locations": module.Answer(storageLocations),
		"usage.traffic":           module.Answer(traffic),
		"resources.find":          module.Answer(findResources),
	})
}

func descriptor() contract.Descriptor {
	storage := contract.ConnectionForm{Kind: "access_key", Fields: []contract.ConnectionField{
		{Key: "accessKey", Label: "Access Key", ProviderLabel: "Access Key", Hint: "Hetzner Console → Security → S3 credentials",
			Required: true, Format: contract.FormatText},
		{Key: "secretKey", Label: "Secret Key", ProviderLabel: "Secret Key", Hint: "Shown once, when the credentials are made",
			Secret: true, Required: true, Format: contract.FormatText},
	}}
	d := contract.Descriptor{
		ID: "hetzner", Name: "Hetzner Cloud", Version: version,
		Description: "German cloud provider with excellent price/performance ratio",
		Logo:        contract.Logo{Type: "image/svg+xml", Data: base64.StdEncoding.EncodeToString(logo)},
		Links: contract.Links{Website: "https://www.hetzner.com/cloud", Documentation: "https://docs.hetzner.cloud/",
			Credentials: "https://docs.hetzner.com/cloud/api/getting-started/generating-api-token/",
			Pricing:     "https://www.hetzner.com/cloud#pricing", Support: "https://community.hetzner.com/",
			DNSDelegation: "https://docs.hetzner.com/dns-console/dns/general/delegating-a-domain-to-hetzner-dns/"},
		Connection: contract.ConnectionForm{Kind: "token", Expires: true, Guide: module.Guide(guide), Fields: []contract.ConnectionField{
			{Key: "token", Label: "API Token", ProviderLabel: "API Token", Hint: "Hetzner Cloud Console → Security → API Tokens → Generate API Token",
				Secret: true, Required: true, Format: contract.FormatText, SavedAs: "apiKey"},
		}},
		Machines: contract.MachineRules{Catalogue: "list", Architectures: []contract.Architecture{contract.X86, contract.ARM}, LiveAvailability: true},
		Servers: &contract.ServerRules{
			Bootstrap:   contract.BootstrapRules{Method: "user_data", MaxBytes: 32768, Encoding: "plain"},
			InitialUser: initialUser, Images: []contract.Image{{OS: "ubuntu", Version: "24.04"}, {OS: "ubuntu", Version: "22.04"}},
			PublicAddress: "at_create", AddressSurvivesStop: true, AddressChoices: []contract.PublicAddress{}, Stop: true,
		},
		Networks: &contract.NetworkRules{Scope: "regional", Required: true, Subnets: true, SubnetPerZone: true,
			Range: contract.PrefixRange{Min: 8, Max: 29}, SubnetRange: contract.PrefixRange{Min: 8, Max: 29}, Attach: "at_create",
			Zones: []contract.NetworkZone{
				{ID: europe, Name: "Europe (Central)", Locations: []string{"fsn1", "nbg1", "hel1"}},
				{ID: "us-east", Name: "US East", Locations: []string{"ash"}},
				{ID: "us-west", Name: "US West", Locations: []string{"hil"}},
				{ID: "ap-southeast", Name: "Asia Pacific (Southeast)", Locations: []string{"sin"}},
			}},
		Firewall:      contract.FirewallRules{Backend: "managed", AllowlistSSH: true, BelongsTo: "account", Attach: "at_create", OutboundRules: true},
		Volumes:       &contract.VolumeRules{Independent: true, ZoneBound: true, OnlineExpand: true, MinGb: 10, StepGb: 1},
		Billing:       &contract.BillingRules{Currency: "EUR", Cycle: "hourly", StoppedServersBilled: true, MonthlyCap: true, AddressBilled: true, MinimumHourly: "0.0056"},
		Beta:          []string{"models"},
		DNS:           &contract.DNSRules{Labels: true, Challenge: &contract.DNSChallenge{Solver: "hetzner", Group: "acme.hetzner.com", Credential: "token"}},
		ObjectStorage: &contract.ObjectStorageRule{Provisioning: "key_required", ForcePathStyle: true, Connection: &storage},
		Models: &contract.ModelsRule{Name: "Hetzner Inference", Endpoint: "https://inference.hetzner.com/v1", AnswersFrom: "Germany and Finland",
			Pricing: "https://www.hetzner.com/ai/inference-api",
			Connection: contract.ConnectionForm{Kind: "api_key", Guide: module.Guide(modelsGuide), Fields: []contract.ConnectionField{
				{Key: "apiKey", Label: "Inference Token", ProviderLabel: "Inference Token", Hint: "Hetzner Console → Inference → Create Inference Token",
					Secret: true, Required: true, Format: contract.FormatText},
			}}},
		// Falkenstein and Nuremberg are 3 ms apart and Helsinki 35 ms from
		// both, so Helsinki votes and never holds the copy a write waits for.
		HighAvailability: []contract.HALayout{{Region: europe, Zones: []string{"fsn1", "nbg1", "hel1"},
			DataZones: []string{"fsn1", "nbg1"}, Validated: true, Measured: true}},
	}
	for _, l := range places {
		d.Locations = append(d.Locations, contract.KnownLocation{ID: l.id, Zone: l.id, Region: l.region, Name: l.city,
			Country: countries[l.code], CountryCode: l.code, Latitude: &l.lat, Longitude: &l.lon})
	}
	return d
}

const europe = "eu-central"

type known struct {
	id, region, city, code string
	lat, lon               float64
}

var places = []known{
	{"fsn1", europe, "Falkenstein", "DE", 50.4777, 12.3649},
	{"nbg1", europe, "Nuremberg", "DE", 49.4521, 11.0767},
	{"hel1", europe, "Helsinki", "FI", 60.1699, 24.9384},
	{"ash", "us-east", "Ashburn, VA", "US", 39.0438, -77.4874},
	{"hil", "us-west", "Hillsboro, OR", "US", 45.5229, -122.9898},
	{"sin", "ap-southeast", "Singapore", "SG", 1.3521, 103.8198},
}

var countries = map[string]string{"DE": "Germany", "FI": "Finland", "US": "United States", "SG": "Singapore"}

func check(ctx context.Context, c *protocol.Connection, _ module.None) (contract.ConnectionReport, error) {
	out := contract.ConnectionReport{Unavailable: []contract.MissingMethod{}, Locations: []contract.Location{}, Limits: []contract.Limit{}, Warnings: []contract.Warning{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	out.Hosts = rest.Hosts(cmp.Or(c.Settings["address"], hcloud.Endpoint))
	found, err := h.Location.All(ctx)
	if err != nil {
		return out, refusal(ctx, err)
	}
	// Hetzner has no way to ask which project a token belongs to.
	sum := sha256.Sum256([]byte("flui-provider-hetzner\x00" + token(c)))
	out.Account = contract.Account{Fingerprint: "hetzner:" + hex.EncodeToString(sum[:12]), FromCredential: true, Kind: contract.AccountUnknown}
	for _, l := range found {
		country := countries[l.Country]
		if country == "" {
			country = l.Country
		}
		out.Locations = append(out.Locations, contract.Location{ID: l.Name, Name: l.City, Zone: l.Name, Region: string(l.NetworkZone), Country: country,
			CountryCode: l.Country, Latitude: &l.Latitude, Longitude: &l.Longitude, Available: true})
	}
	return out, nil
}

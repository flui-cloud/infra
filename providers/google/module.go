package google

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/base64"
	"maps"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const (
	version  = "0.2.0"
	mainRole = "main"
)

//go:embed logo.svg
var logo []byte

//go:embed guide.json
var guide []byte

// Module is the whole provider.
func Module() module.Module {
	methods := map[string]protocol.Handler{
		"connection.check":      module.Answer(check),
		"catalogue.machines":    module.Answer(machines),
		"catalogue.prices":      module.Answer(otherPrices),
		"servers.list":          module.Answer(listServers),
		"servers.get":           module.Answer(getServer),
		"servers.create":        createServer,
		"servers.delete":        deleteServer,
		"servers.power":         power,
		"addresses.list":        module.Answer(listAddresses),
		"addresses.move":        moveAddress,
		"networks.list":         module.Answer(listNetworks),
		"networks.get":          module.Answer(getNetwork),
		"networks.create":       createNetwork,
		"networks.delete":       deleteNetwork,
		"networks.addSubnet":    addSubnet,
		"networks.deleteSubnet": deleteSubnet,
		"firewalls.list":        module.Answer(listFirewalls),
		"firewalls.get":         module.Answer(getFirewall),
		"firewalls.create":      createFirewall,
		"firewalls.setRules":    setRules,
		"firewalls.attach":      guard(true),
		"firewalls.detach":      guard(false),
		"firewalls.delete":      deleteFirewall,
		"volumes.list":          module.Answer(listVolumes),
		"volumes.get":           module.Answer(getVolume),
		"volumes.expand":        expandVolume,
		"volumes.detach":        detachVolume,
		"volumes.delete":        deleteVolume,
		"console.output":        module.Answer(console),
		"resources.find":        module.Answer(findResources),
		"resources.delete":      deleteResources,
		"dns.zones":             module.Answer(listZones),
	}
	maps.Copy(methods, module.DNSMethods(openDomain, defaultTTL))
	return module.New(descriptor(), methods)
}

func descriptor() contract.Descriptor {
	d := contract.Descriptor{
		ID: "google", Name: "Google Cloud", Version: version,
		Beta:          []string{"dns"},
		Description: "Worldwide cloud, billed by the second.",
		Logo:        contract.Logo{Type: "image/svg+xml", Data: base64.StdEncoding.EncodeToString(logo)},
		Links: contract.Links{Website: "https://cloud.google.com/", Documentation: "https://cloud.google.com/compute/docs",
			Credentials: "https://console.cloud.google.com/iam-admin/serviceaccounts", Pricing: "https://cloud.google.com/compute/all-pricing", Support: "https://cloud.google.com/support",
			DNSDelegation: "https://cloud.google.com/dns/docs/update-name-servers"},
		Connection: contract.ConnectionForm{Kind: "service_account", Guide: module.Guide(guide), Fields: []contract.ConnectionField{
			{Key: "serviceAccountKey", Label: "Service account key", ProviderLabel: "JSON key",
				Hint:   "Google Cloud console → IAM and admin → Service accounts → Keys → Add key → JSON. Paste the whole file. The project needs the Compute Engine API turned on.",
				Secret: true, Required: true, Format: contract.FormatJSON},
			{Key: "project", Label: "Project ID", ProviderLabel: "Project ID", Hint: "Only when the servers go in another project than the one of the service account", Format: contract.FormatText},
		}},
		LocatedIDs: true,
		Machines:   contract.MachineRules{Catalogue: "list", Architectures: []contract.Architecture{contract.X86, contract.ARM}},
		Servers: &contract.ServerRules{
			Bootstrap:   contract.BootstrapRules{Method: "user_data", MaxBytes: maxScript, Encoding: "plain"},
			InitialUser: initialUser, Images: []contract.Image{{OS: "ubuntu", Version: "24.04"}, {OS: "ubuntu", Version: "22.04"}},
			PublicAddress: "after_running", AddressChoices: []contract.PublicAddress{contract.NoAddress, contract.FixedAddress}, Stop: true,
		},
		Networks: &contract.NetworkRules{Scope: "regional", Zones: []contract.NetworkZone{}, Required: true, Subnets: true, SubnetPerZone: true,
			Range: contract.PrefixRange{Min: widest, Max: narrowest}, SubnetRange: contract.PrefixRange{Min: widest, Max: narrowest}, Attach: "at_create"},
		Firewall: contract.FirewallRules{Backend: "managed", AllowlistSSH: true, BelongsTo: "network", Attach: "server", OutboundRules: true, CoversPrivateTraffic: true},
		Volumes:  &contract.VolumeRules{Independent: true, ZoneBound: true, OnlineExpand: true, MinGb: smallest, StepGb: 1},
		Billing:  &contract.BillingRules{Currency: "USD", Cycle: "hourly", AddressBilled: true, SystemDiskBilled: true},
	}
	d.DNS = dnsRules(d.Connection.Fields)
	for i := range places {
		p := &places[i]
		d.Locations = append(d.Locations, contract.KnownLocation{ID: p.id, Name: p.name, Country: p.country, CountryCode: p.code, Latitude: &p.lat, Longitude: &p.lon})
	}
	for _, p := range places {
		zones := p.zoneIDs()
		for _, z := range zones {
			d.Locations = append(d.Locations, contract.KnownLocation{ID: z, Zone: z, Region: p.id})
		}
	}
	return d
}

func check(ctx context.Context, c *protocol.Connection, _ module.None) (contract.ConnectionReport, error) {
	out := contract.ConnectionReport{Unavailable: []contract.MissingMethod{}, Locations: []contract.Location{}, Limits: []contract.Limit{}, Warnings: []contract.Warning{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	out.Hosts = rest.Hosts(cmp.Or(c.Settings["address"], "https://compute.googleapis.com"))
	project, err := a.Projects.Get(a.project).Context(ctx).Do()
	if err = said(err); protocol.Is(err, protocol.NotFound) {
		err = protocol.Invalid("project", "There is no project %s at Google Cloud, or this service account cannot see it.", a.project)
	}
	if err != nil {
		return out, err
	}
	out.Account = contract.Account{Fingerprint: "google:" + digits(project.Id), Label: project.Name, Kind: contract.AccountUnknown}
	regions, err := a.regions(ctx)
	if err != nil {
		return out, err
	}
	out.Limits = append(out.Limits, processors("", "CPUS_ALL_REGIONS", project.Quotas)...)
	for _, r := range regions {
		out.Locations = append(out.Locations, location(r))
		out.Limits = append(out.Limits, processors(r.name, "CPUS", r.quotas)...)
	}
	may, err := a.mayReadPrices(ctx)
	if !may && err == nil {
		out.Warnings = append(out.Warnings, contract.Warning{Code: "no_prices",
			Message: "This project may not read prices, so machines are shown without one. Turn on the Cloud Billing API in Google Cloud to see them."})
	}
	return out, err
}

// processors are how many the project may use. A new one starts with few.
func processors(where, metric string, all []*compute.Quota) []contract.Limit {
	for _, q := range all {
		if q.Metric == metric {
			return []contract.Limit{{Name: "vcpu", Location: where, Used: int(q.Usage), Max: int(q.Limit)}}
		}
	}
	return nil
}

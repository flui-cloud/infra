package ovh

import (
	"context"
	_ "embed"
	"encoding/base64"
	"maps"
	"slices"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

//go:embed logo.svg
var logo []byte

//go:embed models_guide.json
var modelsGuide []byte

//go:embed guide.json
var guide []byte

// Module is the whole provider.
func Module() module.Module {
	all := map[string]protocol.Handler{
		"connection.check":        module.Answer(check),
		"catalogue.machines":      module.Answer(machines),
		"catalogue.prices":        module.Answer(getOtherPrices),
		"servers.list":            module.Answer(listServers),
		"servers.get":             module.Answer(getServer),
		"servers.create":          createServer,
		"servers.delete":          deleteServer,
		"servers.power":           power,
		"sshKeys.list":            module.Answer(listKeys),
		"sshKeys.ensure":          module.Answer(ensureKey),
		"sshKeys.delete":          module.Answer(deleteKey),
		"networks.list":           module.Answer(listNetworks),
		"networks.get":            module.Answer(getNetwork),
		"networks.create":         createNetwork,
		"networks.delete":         deleteNetwork,
		"networks.addSubnet":      addSubnet,
		"networks.deleteSubnet":   deleteSubnet,
		"networks.attachServer":   link(true),
		"networks.detachServer":   link(false),
		"volumes.list":            module.Answer(listVolumes),
		"volumes.get":             module.Answer(getVolume),
		"volumes.expand":          expandVolume,
		"volumes.detach":          detachVolume,
		"volumes.delete":          deleteVolume,
		"objectStorage.locations": module.Answer(storageLocations),
		"objectStorage.issueKey":  issueKey,
		"console.output":          module.Answer(console),
		"console.url":             module.Answer(consoleURL),
		"rescue.enter":            enterRescue,
		"rescue.leave":            leaveRescue,
		"dns.zones":               module.Answer(listZones),
		"resources.find":          module.Answer(findResources),
		"resources.delete":        deleteResources,
	}
	maps.Copy(all, module.DNSMethods(openDomain, defaultTTL))
	return module.New(descriptor(), all)
}

func descriptor() contract.Descriptor {
	d := contract.Descriptor{
		ID: "ovh", Name: "OVHcloud", Version: version,
		Description: "European public cloud, billed by the hour.",
		Logo:        contract.Logo{Type: "image/svg+xml", Data: base64.StdEncoding.EncodeToString(logo)},
		Links: contract.Links{Website: "https://www.ovhcloud.com/en/public-cloud/", Documentation: "https://help.ovhcloud.com/csm/en-public-cloud-compute",
			Pricing: "https://www.ovhcloud.com/en/public-cloud/prices/", Support: "https://help.ovhcloud.com/",
			DNSDelegation: "https://docs.ovhcloud.com/en/guides/web-cloud/domains/dns-zone-create"},
		Connection: contract.ConnectionForm{Kind: "user_password", Guide: module.Guide(guide), Fields: []contract.ConnectionField{
			{Key: "username", Label: "OpenStack username", ProviderLabel: "OS_USERNAME", Hint: "OVH Manager → Public Cloud → Users & Roles",
				Required: true, Format: contract.FormatText, SavedAs: "accessKey"},
			{Key: "password", Label: "OpenStack password", ProviderLabel: "OS_PASSWORD", Hint: "Set when the OpenStack user was created",
				Secret: true, Required: true, Format: contract.FormatText, SavedAs: "secretKey"},
		}},
		LocatedIDs: true,
		Machines:   contract.MachineRules{Catalogue: "list", Architectures: []contract.Architecture{contract.X86}, WithoutCredential: true},
		Servers: &contract.ServerRules{
			Bootstrap:   contract.BootstrapRules{Method: "user_data", MaxBytes: (maxUserData - len(privateNIC)) / 1000 * 1000, Encoding: "plain"},
			InitialUser: "ubuntu", Images: []contract.Image{{OS: "ubuntu", Version: "24.04"}, {OS: "ubuntu", Version: "22.04"}},
			PublicAddress: "after_running", AddressSurvivesStop: true, AddressChoices: []contract.PublicAddress{}, Stop: true,
		},
		Networks: &contract.NetworkRules{Scope: "regional", Zones: []contract.NetworkZone{}, Required: true, Subnets: true, SubnetPerZone: true,
			Range: contract.PrefixRange{Min: 8, Max: 30}, SubnetRange: contract.PrefixRange{Min: 8, Max: 30}, Attach: "after_create"},
		// OVHcloud's own firewall groups come with a limit of zero.
		Firewall:      contract.FirewallRules{Backend: "host"},
		Volumes:       &contract.VolumeRules{Independent: true, ZoneBound: true, OnlineExpand: true, MinGb: 1, StepGb: 1},
		Billing:       &contract.BillingRules{Currency: "EUR", Cycle: "hourly", StoppedServersBilled: true, MinimumHourly: "0.0104"},
		ObjectStorage: &contract.ObjectStorageRule{Provisioning: "full", ForcePathStyle: true},
		Beta:          []string{"dns", "models"},
		DNS:           dnsRules(),
		Models: &contract.ModelsRule{Name: "OVHcloud AI Endpoints", Endpoint: "https://oai.endpoints.kepler.ai.cloud.ovh.net/v1", AnswersFrom: "Europe",
			Pricing: "https://www.ovhcloud.com/en/public-cloud/ai-endpoints/catalog/",
			Connection: contract.ConnectionForm{Kind: "api_key", Guide: module.Guide(modelsGuide), Fields: []contract.ConnectionField{
				{Key: "apiKey", Label: "API key", ProviderLabel: "API key", Hint: "Public Cloud → AI Endpoints → API keys",
					Secret: true, Required: true, Format: contract.FormatText},
			}}},
	}
	for _, id := range listed {
		l := location(id)
		d.Locations = append(d.Locations, contract.KnownLocation{ID: l.ID, Name: l.Name, Country: l.Country, CountryCode: l.CountryCode,
			Latitude: l.Latitude, Longitude: l.Longitude})
	}
	for _, region := range measured {
		zones := zonesOf(region)
		d.HighAvailability = append(d.HighAvailability, contract.HALayout{Region: region, Zones: zones, DataZones: zones, Validated: true, Measured: true})
		for _, z := range zones {
			d.Locations = append(d.Locations, contract.KnownLocation{ID: z, Zone: z, Region: region})
		}
	}
	return d
}

func check(ctx context.Context, c *protocol.Connection, _ module.None) (contract.ConnectionReport, error) {
	out := contract.ConnectionReport{Unavailable: []contract.MissingMethod{}, Locations: []contract.Location{}, Limits: []contract.Limit{}, Warnings: []contract.Warning{}}
	s, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	out.Hosts = rest.Hosts(setting(c, "authUrl", defaultURL))
	// OVHcloud does not tell a trial from any other project.
	out.Account = contract.Account{Fingerprint: "ovh:" + s.ProjectID(), Label: s.ProjectName(), Kind: contract.AccountUnknown}
	regions := usable(s)
	if len(regions) == 0 {
		return out, protocol.Errorf(protocol.PermissionDenied, "This user can sign in but has no location where it can make servers. Give it the Administrator role in the OVHcloud Manager.")
	}
	slices.Sort(regions)
	for _, r := range regions {
		if l := location(r); !slices.ContainsFunc(out.Locations, func(o contract.Location) bool { return o.ID == l.ID }) {
			out.Locations = append(out.Locations, l)
		}
	}
	type answer struct {
		limits openstack.Limits
		known  bool
	}
	limits, err := module.Everywhere(ctx, regions, func(ctx context.Context, region string) (answer, error) {
		l, err := s.Limits(ctx, region)
		if protocol.Is(err, protocol.InvalidCredentials) {
			return answer{}, err
		}
		return answer{l, err == nil}, nil
	})
	if err != nil {
		return out, err
	}
	for i, a := range limits {
		if a.known {
			out.Limits = append(out.Limits, contract.Limit{Name: "vcpu", Location: regions[i], Used: a.limits.TotalCoresUsed, Max: a.limits.MaxTotalCores},
				contract.Limit{Name: "servers", Location: regions[i], Used: a.limits.TotalInstancesUsed, Max: a.limits.MaxTotalInstances})
		}
	}
	return out, nil
}

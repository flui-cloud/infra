package oracle

import (
	"context"
	_ "embed"
	"encoding/base64"
	"maps"

	"github.com/oracle/oci-go-sdk/v65/identity"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const version = "0.3.0"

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
		"resources.find":        module.Answer(findResources),
		"resources.delete":      deleteResources,
		"dns.zones":             module.Answer(listZones),
	}
	maps.Copy(methods, module.DNSMethods(openDomain, defaultTTL))
	return module.New(descriptor(), methods)
}

func descriptor() contract.Descriptor {
	d := contract.Descriptor{
		ID: "oracle", Name: "Oracle Cloud", Version: version,
		Description: "Worldwide cloud, with an ARM machine free for everybody.",
		Logo:        contract.Logo{Type: "image/svg+xml", Data: base64.StdEncoding.EncodeToString(logo)},
		Links: contract.Links{Website: "https://www.oracle.com/cloud/", Documentation: "https://docs.oracle.com/iaas/Content/home.htm",
			Credentials: "https://cloud.oracle.com/identity/domains/my-profile/auth-tokens", Pricing: "https://www.oracle.com/cloud/price-list/", Support: "https://support.oracle.com/",
			DNSDelegation: "https://docs.oracle.com/en-us/iaas/Content/DNS/Concepts/gettingstarted_topic-Delegating_Your_Zone.htm"},
		Connection: contract.ConnectionForm{Kind: "api_key", Guide: module.Guide(guide), Fields: []contract.ConnectionField{
			{Key: "configuration", Label: "Configuration", ProviderLabel: "Configuration file preview",
				Hint:     "Oracle Cloud console → your profile → Tokens and keys → API keys → Add API key. Download the private key, press Add, and paste here the text that is shown.",
				Required: true, Format: contract.FormatMultiline},
			{Key: "privateKey", Label: "Private key", ProviderLabel: "Private key", Hint: "The .pem file downloaded while adding the key. Paste all of it.",
				Secret: true, Required: true, Format: contract.FormatPEM},
			{Key: "compartment", Label: "Compartment", ProviderLabel: "Compartment OCID", Hint: "Only when the servers go in a compartment and not in the root of the account", Format: contract.FormatText},
		}},
		LocatedIDs: true,
		Machines:   contract.MachineRules{Catalogue: "list", Architectures: []contract.Architecture{contract.X86, contract.ARM}, LiveAvailability: true},
		Servers: &contract.ServerRules{
			Bootstrap:   contract.BootstrapRules{Method: "user_data", MaxBytes: maxScript - 200, Encoding: "gzip"},
			InitialUser: initialUser, Images: []contract.Image{{OS: "ubuntu", Version: "24.04"}, {OS: "ubuntu", Version: "22.04"}},
			PublicAddress: "after_running", AddressSurvivesStop: true, AddressChoices: []contract.PublicAddress{contract.NoAddress, contract.FixedAddress}, Stop: true,
		},
		Networks: &contract.NetworkRules{Scope: "regional", Zones: []contract.NetworkZone{}, Required: true, Subnets: true,
			Range: contract.PrefixRange{Min: widest, Max: narrowest}, SubnetRange: contract.PrefixRange{Min: widest, Max: narrowest}, Attach: "at_create"},
		Firewall:      contract.FirewallRules{Backend: "managed", AllowlistSSH: true, BelongsTo: "network", Attach: "server", CoversPrivateTraffic: true},
		Volumes:       &contract.VolumeRules{Independent: true, ZoneBound: true, OnlineExpand: true, MinGb: smallest, StepGb: 1},
		Billing:       &contract.BillingRules{Currency: currency, Cycle: "hourly", SystemDiskBilled: true},
		ObjectStorage: storage(),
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
		if len(zones) > 2 {
			d.HighAvailability = append(d.HighAvailability, contract.HALayout{Region: p.id, Zones: zones, DataZones: zones})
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
	home, err := a.in(a.home)
	if err != nil {
		return out, err
	}
	out.Hosts = rest.Hosts(home.identity.Host, home.compute.Host)
	out.Account = contract.Account{Fingerprint: "oracle:" + hash(a.tenancy+"\n"+a.compartment, 24), Kind: contract.AccountUnknown}
	owner, err := home.identity.GetTenancy(ctx, identity.GetTenancyRequest{TenancyId: &a.tenancy})
	// Not every user may read the name of the account it is in.
	if err = said(err); err != nil && !protocol.Is(err, protocol.NotFound) {
		return out, err
	}
	out.Account.Label = value(owner.Name)
	regions, err := a.opened(ctx)
	if err != nil {
		return out, err
	}
	for _, o := range regions {
		out.Locations = append(out.Locations, location(o.name))
	}
	if _, err := home.networks(ctx); err != nil {
		return out, err
	}
	if _, err := a.list(ctx); err != nil {
		out.Warnings = append(out.Warnings, contract.Warning{Code: "no_prices", Message: "Oracle Cloud's price list could not be read, so machines are shown without a price for now."})
	}
	return out, ctx.Err()
}

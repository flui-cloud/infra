package azure

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/base64"
	"maps"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armsubscriptions/v2"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const version = "0.2.0"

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
		ID: "azure", Name: "Microsoft Azure", Version: version,
		Description: "Worldwide cloud of Microsoft.",
		Logo:        contract.Logo{Type: "image/svg+xml", Data: base64.StdEncoding.EncodeToString(logo)},
		Links: contract.Links{Website: "https://azure.microsoft.com/", Documentation: "https://learn.microsoft.com/azure/virtual-machines/",
			Credentials: "https://portal.azure.com/#view/Microsoft_AAD_RegisteredApps/ApplicationsListBlade", Pricing: "https://azure.microsoft.com/pricing/calculator/", Support: "https://azure.microsoft.com/support/",
			DNSDelegation: "https://learn.microsoft.com/azure/dns/dns-delegate-domain-azure-dns"},
		Connection: contract.ConnectionForm{Kind: "service_account", Guide: module.Guide(guide), Fields: []contract.ConnectionField{
			{Key: "tenant", Label: "Directory ID", ProviderLabel: "Directory (tenant) ID", Hint: "Azure portal → App registrations → New registration. It is on the page of the new application.",
				Required: true, Format: contract.FormatText},
			{Key: "client", Label: "Application ID", ProviderLabel: "Application (client) ID", Hint: "On the same page.", Required: true, Format: contract.FormatText},
			{Key: "clientSecret", Label: "Client secret", ProviderLabel: "Value", Hint: "In the application → Certificates and secrets → New client secret. Copy the Value, not the Secret ID: it is shown only once.",
				Secret: true, Required: true, Format: contract.FormatText},
			{Key: "subscription", Label: "Subscription ID", ProviderLabel: "Subscription ID",
				Hint: "Azure portal → Subscriptions. There, under Access control, give the application the role Contributor. For one resource group only: Reader there, and Contributor in the group.", Required: true, Format: contract.FormatText},
			{Key: "resourceGroup", Label: "Resource group", ProviderLabel: "Resource group", Hint: "Where everything is made. Without one, Flui makes a group called " + defaultGroup + ".", Format: contract.FormatText},
		}},
		LocatedIDs: true,
		Machines:   contract.MachineRules{Catalogue: "list", Architectures: []contract.Architecture{contract.X86, contract.ARM}},
		Servers: &contract.ServerRules{
			Bootstrap:   contract.BootstrapRules{Method: "user_data", MaxBytes: maxScript, Encoding: "plain"},
			InitialUser: initialUser, Images: []contract.Image{{OS: "ubuntu", Version: "24.04"}, {OS: "ubuntu", Version: "22.04"}},
			PublicAddress: "after_running", AddressSurvivesStop: true, AddressChoices: []contract.PublicAddress{contract.NoAddress, contract.FixedAddress}, Stop: true,
		},
		Networks: &contract.NetworkRules{Scope: "regional", Zones: []contract.NetworkZone{}, Required: true, Subnets: true,
			Range: contract.PrefixRange{Min: widest, Max: narrowest}, SubnetRange: contract.PrefixRange{Min: widest, Max: narrowest}, Attach: "at_create"},
		// In Azure a firewall is in a region: the network says which.
		Firewall: contract.FirewallRules{Backend: "managed", AllowlistSSH: true, BelongsTo: "network", Attach: "server", OutboundRules: true, CoversPrivateTraffic: true},
		Volumes:  &contract.VolumeRules{Independent: true, ZoneBound: true, OnlineExpand: true, MinGb: 1, StepGb: 1},
		Billing:  &contract.BillingRules{Currency: currency, Cycle: "hourly", AddressBilled: true, SystemDiskBilled: true},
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
	out.Hosts = rest.Hosts(cmp.Or(c.Settings["address"], manager), cmp.Or(c.Settings["address"], signIn))
	s, err := a.about.Get(ctx, a.subscription, nil)
	if err = said(err); protocol.Is(err, protocol.NotFound) {
		err = protocol.Errorf(protocol.PermissionDenied, "Azure knows no such subscription, or this application has no role in it.")
	}
	if err != nil {
		return out, err
	}
	if state := value(s.State); state == armsubscriptions.SubscriptionStateDisabled || state == armsubscriptions.SubscriptionStateDeleted {
		return out, protocol.Errorf(protocol.PermissionDenied, "This subscription of Azure is turned off. A free trial ends after 30 days, or when its credit does.")
	}
	out.Account = contract.Account{Fingerprint: "azure:" + hash(a.subscription+"\n"+strings.ToLower(a.group), 24), Label: value(s.DisplayName), Kind: contract.AccountStandard}
	if quota := value(orNew(s.SubscriptionPolicies).QuotaID); strings.HasPrefix(quota, "FreeTrial") {
		out.Account.Kind = contract.AccountTrial
	}
	regions, err := a.opened(ctx)
	if err != nil {
		return out, err
	}
	for _, o := range regions {
		out.Locations = append(out.Locations, o.location())
	}
	if _, err := a.allNetworks(ctx); err != nil {
		return out, err
	}
	if len(regions) > 0 {
		if _, err := a.sizes(ctx, regions[0].name); err != nil {
			return out, err
		}
	}
	if _, _, err := pricePage(ctx, a.priceQuery("meterName eq '"+addressLine+"'")); err != nil {
		out.Warnings = append(out.Warnings, contract.Warning{Code: "no_prices", Message: "Azure's price list could not be read, so machines are shown without a price for now."})
	}
	return out, ctx.Err()
}

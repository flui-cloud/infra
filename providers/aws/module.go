package aws

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/base64"
	"maps"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/service/freetier"
	"github.com/aws/aws-sdk-go-v2/service/freetier/types"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

//go:embed logo.svg
var logo []byte

//go:embed guide.json
var guide []byte

// Module is the whole provider.
func Module() module.Module {
	methods := map[string]protocol.Handler{
		"connection.check":        module.Answer(check),
		"catalogue.machines":      module.Answer(machines),
		"catalogue.prices":        module.Answer(otherPrices),
		"servers.list":            module.Answer(listServers),
		"servers.get":             module.Answer(getServer),
		"servers.create":          createServer,
		"servers.delete":          deleteServer,
		"servers.power":           power,
		"addresses.list":          module.Answer(listAddresses),
		"addresses.move":          moveAddress,
		"sshKeys.list":            module.Answer(listKeys),
		"sshKeys.ensure":          module.Answer(ensureKey),
		"sshKeys.delete":          module.Answer(deleteKey),
		"networks.list":           module.Answer(listNetworks),
		"networks.get":            module.Answer(getNetwork),
		"networks.create":         createNetwork,
		"networks.delete":         deleteNetwork,
		"networks.addSubnet":      addSubnet,
		"networks.deleteSubnet":   deleteSubnet,
		"firewalls.list":          module.Answer(listFirewalls),
		"firewalls.get":           module.Answer(getFirewall),
		"firewalls.create":        createFirewall,
		"firewalls.setRules":      setRules,
		"firewalls.attach":        guard(true),
		"firewalls.detach":        guard(false),
		"firewalls.delete":        deleteFirewall,
		"volumes.list":            module.Answer(listVolumes),
		"volumes.get":             module.Answer(getVolume),
		"volumes.expand":          expandVolume,
		"volumes.detach":          detachVolume,
		"volumes.delete":          deleteVolume,
		"dns.zones":               module.Answer(listZones),
		"objectStorage.locations": module.Answer(storageLocations),
		"console.output":          module.Answer(console),
		"resources.find":          module.Answer(findResources),
		"resources.delete":        deleteResources,
	}
	maps.Copy(methods, module.DNSMethods(openDomain, defaultTTL))
	return module.New(descriptor(), methods)
}

func descriptor() contract.Descriptor {
	d := contract.Descriptor{
		ID: "aws", Name: "Amazon Web Services", Version: version,
		Description: "Worldwide cloud, billed by the second.",
		Logo:        contract.Logo{Type: "image/svg+xml", Data: base64.StdEncoding.EncodeToString(logo)},
		Links: contract.Links{Website: "https://aws.amazon.com/", Documentation: "https://docs.aws.amazon.com/ec2/",
			Credentials: "https://console.aws.amazon.com/iam/home#/users", Pricing: "https://aws.amazon.com/ec2/pricing/on-demand/", Support: "https://aws.amazon.com/support/",
			DNSDelegation: "https://docs.aws.amazon.com/Route53/latest/DeveloperGuide/MigratingDNS.html"},
		Connection: contract.ConnectionForm{Kind: "access_key", Guide: module.Guide(guide), Fields: []contract.ConnectionField{
			{Key: "accessKeyId", Label: "Access key ID", ProviderLabel: "AWS_ACCESS_KEY_ID", Hint: "AWS console → IAM → Users → Security credentials",
				Required: true, Format: contract.FormatText, SavedAs: "accessKey"},
			{Key: "secretAccessKey", Label: "Secret access key", ProviderLabel: "AWS_SECRET_ACCESS_KEY", Hint: "Shown once, when the access key was created",
				Secret: true, Required: true, Format: contract.FormatText, SavedAs: "secretKey"},
		}},
		LocatedIDs: true,
		Machines:   contract.MachineRules{Catalogue: "list", Architectures: []contract.Architecture{contract.X86, contract.ARM}},
		Servers: &contract.ServerRules{
			Bootstrap:   contract.BootstrapRules{Method: "user_data", MaxBytes: maxUserData, Encoding: "gzip"},
			InitialUser: "ubuntu", Images: []contract.Image{{OS: "ubuntu", Version: "24.04"}, {OS: "ubuntu", Version: "22.04"}},
			PublicAddress: "after_running", AddressChoices: []contract.PublicAddress{contract.NoAddress, contract.FixedAddress}, Stop: true,
		},
		Networks: &contract.NetworkRules{Scope: "regional", Zones: []contract.NetworkZone{}, Required: true, Subnets: true, SubnetPerZone: true,
			Range: contract.PrefixRange{Min: widest, Max: narrowest}, SubnetRange: contract.PrefixRange{Min: widest, Max: narrowest}, Attach: "at_create"},
		Firewall:      contract.FirewallRules{Backend: "managed", AllowlistSSH: true, BelongsTo: "network", Attach: "server", OutboundRules: true, CoversPrivateTraffic: true},
		Volumes:       &contract.VolumeRules{Independent: true, ZoneBound: true, OnlineExpand: true, MinGb: 1, StepGb: 1},
		Billing:       &contract.BillingRules{Currency: "USD", Cycle: "hourly", AddressBilled: true, SystemDiskBilled: true},
		Beta:          []string{"dns"},
		DNS:           dns(),
		ObjectStorage: storage(),
	}
	for i := range places {
		p := &places[i]
		d.Locations = append(d.Locations, contract.KnownLocation{ID: p.id, Name: p.name, Country: p.country, CountryCode: p.code, Latitude: &p.lat, Longitude: &p.lon})
	}
	for _, p := range places {
		zones := p.zoneIDs()
		if len(zones) == 0 {
			continue
		}
		for _, z := range zones {
			d.Locations = append(d.Locations, contract.KnownLocation{ID: z, Zone: z, Region: p.id})
		}
	}
	return d
}

// plan reads whether this is a trial. Without the permission it is unknown.
func (a account) plan(ctx context.Context) contract.Account {
	out := contract.Account{Kind: contract.AccountUnknown}
	said, err := aws.Ask(ctx, a.FreeTier().GetAccountPlanState, &freetier.GetAccountPlanStateInput{})
	if err != nil {
		return out
	}
	switch said.AccountPlanType {
	case types.AccountPlanTypeFree:
		out.Kind = contract.AccountTrial
	case types.AccountPlanTypePaid:
		out.Kind = contract.AccountStandard
	}
	if left := said.AccountPlanRemainingCredits; left != nil {
		out.CreditLeft = &contract.Money{Net: strconv.FormatFloat(left.Amount, 'f', 2, 64), Currency: string(left.Unit)}
	}
	out.EndsAt = said.AccountPlanExpirationDate
	return out
}

func check(ctx context.Context, c *protocol.Connection, _ module.None) (contract.ConnectionReport, error) {
	out := contract.ConnectionReport{Unavailable: []contract.MissingMethod{}, Locations: []contract.Location{}, Limits: []contract.Limit{}, Warnings: []contract.Warning{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	out.Hosts = rest.Hosts(cmp.Or(a.Address, "https://ec2."+home+".amazonaws.com"))
	id, err := a.Identity(ctx)
	if err != nil {
		return out, err
	}
	out.Account = a.plan(ctx)
	out.Account.Fingerprint, out.Account.Label = "aws:"+id, "AWS account "+id
	regions, err := a.regions(ctx)
	if err != nil {
		return out, err
	}
	for _, r := range regions {
		out.Locations = append(out.Locations, location(r))
	}
	if _, err := a.products(ctx, theServers, map[string]string{"regionCode": home}, 1); protocol.Is(err, protocol.PermissionDenied) {
		out.Warnings = append(out.Warnings, contract.Warning{Code: "no_prices",
			Message: "This access key may not read prices, so machines are shown without one. Add the permission pricing:GetProducts to see them."})
	}
	return out, nil
}

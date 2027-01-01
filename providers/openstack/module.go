package openstack

import (
	_ "embed"
	"encoding/base64"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

//go:embed logo.svg
var logo []byte

//go:embed guide.json
var guide []byte

// Module is the whole provider.
func Module() module.Module {
	return module.New(descriptor(), map[string]protocol.Handler{
		"connection.check":      module.Answer(check),
		"catalogue.machines":    module.Answer(machines),
		"servers.list":          module.Answer(listServers),
		"servers.get":           module.Answer(getServer),
		"servers.create":        createServer,
		"servers.delete":        deleteServer,
		"servers.power":         power,
		"sshKeys.list":          module.Answer(listKeys),
		"sshKeys.ensure":        module.Answer(ensureKey),
		"sshKeys.delete":        module.Answer(deleteKey),
		"networks.list":         module.Answer(listNetworks),
		"networks.get":          module.Answer(getNetwork),
		"networks.create":       createNetwork,
		"networks.delete":       deleteNetwork,
		"networks.addSubnet":    addSubnet,
		"networks.deleteSubnet": deleteSubnet,
		"networks.attachServer": link(true),
		"networks.detachServer": link(false),
		"volumes.list":          module.Answer(listVolumes),
		"volumes.get":           module.Answer(getVolume),
		"volumes.expand":        expandVolume,
		"volumes.detach":        detachVolume,
		"volumes.delete":        deleteVolume,
		"console.output":        module.Answer(console),
		"console.url":           module.Answer(consoleURL),
		"resources.find":        module.Answer(findResources),
		"resources.delete":      deleteResources,
	})
}

func descriptor() contract.Descriptor {
	return contract.Descriptor{
		ID: "openstack", Name: "OpenStack", Version: version,
		Description: "Any cloud built with OpenStack, public or run by your company.",
		Logo:        contract.Logo{Type: "image/svg+xml", Data: base64.StdEncoding.EncodeToString(logo)},
		Links: contract.Links{Website: "https://www.openstack.org/", Documentation: "https://docs.openstack.org/",
			Credentials: "https://docs.openstack.org/keystone/latest/user/application_credentials.html"},
		Connection: contract.ConnectionForm{Kind: "file", Expires: true, Guide: module.Guide(guide), Fields: []contract.ConnectionField{
			{Key: "credentials", Label: "Credential file", ProviderLabel: "clouds.yaml", Hint: "Identity → Application Credentials → Create Application Credential → Download clouds.yaml. An openrc file works too.",
				Secret: true, Required: true, Format: contract.FormatMultiline},
			{Key: "password", Label: "Password", ProviderLabel: "Password", Hint: "Only when the file is of a user. The file of an application credential needs none.", Secret: true, Format: contract.FormatText},
			{Key: "certificate", Label: "Certificate", ProviderLabel: "CA certificate", Hint: "Only when the cloud has a certificate of its own. It starts with -----BEGIN CERTIFICATE-----.", Format: contract.FormatPEM},
			{Key: "publicNetwork", Label: "Public network", ProviderLabel: "External network", Hint: "Only when there is more than one. Network → Networks shows the names.", Format: contract.FormatText},
			{Key: "publicAddresses", Label: "Public addresses", ProviderLabel: "Floating IPs", Hint: "Write floating or direct, only when the choice Flui makes is not the right one.", Format: contract.FormatText},
		}},
		LocatedIDs: true,
		Machines:   contract.MachineRules{Catalogue: "list", Architectures: []contract.Architecture{contract.X86}},
		Servers: &contract.ServerRules{
			Bootstrap:   contract.BootstrapRules{Method: "user_data", MaxBytes: maxUserData, Encoding: "plain"},
			InitialUser: initialUser, Images: []contract.Image{{OS: "ubuntu", Version: "24.04"}, {OS: "ubuntu", Version: "22.04"}},
			PublicAddress: "after_running", AddressSurvivesStop: true, AddressChoices: []contract.PublicAddress{}, Stop: true,
		},
		Networks: &contract.NetworkRules{Scope: "regional", Zones: []contract.NetworkZone{}, Required: true, Subnets: true, SubnetPerZone: true,
			Range: contract.PrefixRange{Min: 8, Max: 29}, SubnetRange: contract.PrefixRange{Min: 8, Max: 29}, Attach: "at_create"},
		// The firewall is the one on the server: how many security groups a
		// project may have is different on every cloud, and can be none.
		Firewall: contract.FirewallRules{Backend: "host"},
		Volumes:  &contract.VolumeRules{Independent: true, ZoneBound: true, OnlineExpand: true, MinGb: 1, StepGb: 1},
	}
}

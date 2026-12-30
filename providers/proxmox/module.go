// Package proxmox is the Proxmox VE module.
package proxmox

import (
	_ "embed"
	"encoding/base64"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

const (
	version = "0.1.0"
	// oldest is the first one that imports an image it downloaded by itself.
	oldest = "8.4"
	// region holds every computer: servers on different ones share the network.
	region = "proxmox"
)

//go:embed logo.svg
var logo []byte

//go:embed guide.json
var guide []byte

// Module is the whole provider.
func Module() module.Module {
	return module.New(descriptor(), map[string]protocol.Handler{
		"connection.check":   module.Answer(check),
		"catalogue.machines": module.Answer(machines),
		"servers.list":       module.Answer(listServers),
		"servers.get":        module.Answer(getServer),
		creating:             createServer,
		deleting:             deleteServer,
		switching:            power,
		"volumes.list":       module.Answer(listVolumes),
		"volumes.get":        module.Answer(getVolume),
		enlarging:            expandVolume,
		"resources.find":     module.Answer(findResources),
		"resources.delete":   deleteResources,
	})
}

func descriptor() contract.Descriptor {
	return contract.Descriptor{
		ID: "proxmox", Name: "Proxmox VE", Version: version,
		Description: "Your own computers, turned into servers by Proxmox VE.",
		Logo:        contract.Logo{Type: "image/svg+xml", Data: base64.StdEncoding.EncodeToString(logo)},
		Links: contract.Links{Website: "https://www.proxmox.com/", Documentation: "https://pve.proxmox.com/pve-docs/",
			Credentials: "https://pve.proxmox.com/pve-docs/chapter-pveum.html#pveum_tokens", Support: "https://forum.proxmox.com/"},
		Connection: contract.ConnectionForm{Kind: "token", Guide: module.Guide(guide), Fields: []contract.ConnectionField{
			{Key: "address", Label: "Address", ProviderLabel: "Address", Hint: "The one you open Proxmox with, for example https://pve.example.com:8006. Flui has to be able to reach it.",
				Required: true, Format: contract.FormatURL},
			{Key: "tokenId", Label: "Token ID", ProviderLabel: "Token ID", Hint: "Proxmox → Datacenter → Permissions → API Tokens → Add. It is written user@realm!name. With Privilege Separation on, give the token its own permission too.",
				Required: true, Format: contract.FormatText},
			{Key: "token", Label: "Token secret", ProviderLabel: "Secret", Hint: "Shown only once, when the token is made.", Secret: true, Required: true, Format: contract.FormatText},
			{Key: "fingerprint", Label: "Certificate fingerprint", ProviderLabel: "Fingerprint", Hint: "Needed when the certificate is the one Proxmox made by itself. Proxmox → the node → System → Certificates → pve-ssl.pem.", Format: contract.FormatText},
			{Key: "addresses", Label: "Free addresses", ProviderLabel: "Free addresses", Hint: "The first and the last address of your network that nothing else uses, and the size of the network, for example 192.168.1.50-192.168.1.80/24. Every server gets one. Keep them out of the range your router gives out.",
				Required: true, Format: contract.FormatText},
			{Key: "gateway", Label: "Gateway", ProviderLabel: "Gateway", Hint: "The address of your router on that network, for example 192.168.1.1.", Required: true, Format: contract.FormatText},
			{Key: "dns", Label: "DNS servers", ProviderLabel: "DNS servers", Hint: "Only if your network has its own. Otherwise public ones are used.", Format: contract.FormatText},
			{Key: "storage", Label: "Storage for disks", ProviderLabel: "Storage", Hint: "Where the disks of the servers go. Needed when there is more than one.", Format: contract.FormatText},
			{Key: "images", Label: "Storage for images", ProviderLabel: "Storage", Hint: "Where the image of the system is kept. Its content has to include Import.", Format: contract.FormatText},
			{Key: "bridge", Label: "Network bridge", ProviderLabel: "Bridge", Hint: "The network the servers are on. Without a choice, vmbr0.", Format: contract.FormatText},
		}},
		Machines: contract.MachineRules{Catalogue: "list", Architectures: []contract.Architecture{contract.X86}, LiveAvailability: true},
		Servers: &contract.ServerRules{
			Bootstrap:   contract.BootstrapRules{Method: "ssh"},
			InitialUser: initialUser, Images: []contract.Image{{OS: "ubuntu", Version: "24.04"}, {OS: "ubuntu", Version: "22.04"}},
			PublicAddress: "none", AddressSurvivesStop: true, AddressChoices: []contract.PublicAddress{}, Stop: true, AssignedNetworkAddress: true,
		},
		Firewall: contract.FirewallRules{Backend: "host"},
		Volumes:  &contract.VolumeRules{ZoneBound: true, OnlineExpand: true, MinGb: 1, StepGb: 1},
	}
}

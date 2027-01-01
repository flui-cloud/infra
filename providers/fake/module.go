package fake

import (
	"context"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const location = "nowhere-1"

// Module is the whole provider.
func Module() module.Module {
	return module.New(descriptor(), map[string]protocol.Handler{
		"connection.check":        module.Answer(check),
		"catalogue.machines":      module.Answer(machines),
		"catalogue.prices":        module.Answer(prices),
		"servers.list":            module.Answer(listServers),
		"servers.get":             read(servers, toServer),
		"servers.create":          createServer,
		"servers.delete":          deleteOne(contract.TypeServer, volumes, "server"),
		"servers.power":           power,
		"sshKeys.list":            module.Answer(listKeys),
		"sshKeys.ensure":          module.Answer(ensureKey),
		"sshKeys.delete":          module.Answer(deleteKey),
		"networks.list":           module.Answer(listNetworks),
		"networks.get":            module.Answer(getNetwork),
		"networks.create":         createNetwork,
		"networks.delete":         deleteOne(contract.TypeNetwork, subnets, "network"),
		"networks.addSubnet":      addSubnet,
		"networks.deleteSubnet":   deleteSubnet,
		"networks.attachServer":   networkLink(true),
		"networks.detachServer":   networkLink(false),
		"firewalls.list":          module.Answer(listFirewalls),
		"firewalls.get":           read(firewalls, toFirewall),
		"firewalls.create":        createFirewall,
		"firewalls.setRules":      setRules,
		"firewalls.attach":        firewallLink(true),
		"firewalls.detach":        firewallLink(false),
		"firewalls.delete":        deleteOne(contract.TypeFirewall, "", ""),
		"volumes.list":            module.Answer(listVolumes),
		"volumes.get":             read(volumes, toVolume),
		"volumes.expand":          expand,
		"volumes.detach":          detach,
		"volumes.delete":          deleteOne(contract.TypeVolume, "", ""),
		"dns.zones":               module.Answer(zones),
		"dns.records":             module.Answer(listRecords),
		"dns.set":                 module.Answer(setRecords),
		"dns.create":              module.Answer(createRecord),
		"dns.update":              module.Answer(updateRecord),
		"dns.delete":              module.Answer(deleteRecord),
		"objectStorage.locations": module.Answer(storageLocations),
		"objectStorage.issueKey":  issueKey,
		"objectStorage.revokeKey": revokeKey,
		"console.output":          module.Answer(console),
		"console.url":             module.Answer(consoleURL),
		"rescue.enter":            rescue(true),
		"rescue.leave":            rescue(false),
		"usage.traffic":           module.Answer(traffic),
		"resources.find":          module.Answer(findResources),
		"resources.delete":        deleteResources,
	})
}

func descriptor() contract.Descriptor {
	return contract.Descriptor{
		ID: "fake", Name: "Fake Cloud", Version: version,
		Description: "A provider that does not exist, for tests.",
		Logo:        contract.Logo{Type: "image/svg+xml", Data: "PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciLz4="},
		Links:       contract.Links{Website: "https://example.com", Documentation: "https://example.com/docs"},
		Connection: contract.ConnectionForm{Kind: "api_key", Fields: []contract.ConnectionField{
			{Key: "token", Label: "Token", ProviderLabel: "API token", Hint: "Any test token", Secret: true, Required: true, Format: contract.FormatText, SavedAs: "apiKey"},
			{Key: "endpoint", Label: "Address", ProviderLabel: "Endpoint", Hint: "Where the simulated service listens", Required: true, Format: contract.FormatURL},
		}},
		Machines: contract.MachineRules{Catalogue: "list", Architectures: []contract.Architecture{contract.X86, contract.ARM}, LiveAvailability: true, WithoutCredential: true},
		Servers: &contract.ServerRules{
			Bootstrap:   contract.BootstrapRules{Method: "user_data", MaxBytes: 32000, Encoding: "plain"},
			InitialUser: "root", Images: []contract.Image{{OS: "ubuntu", Version: "24.04"}},
			PublicAddress: "at_create", AddressSurvivesStop: true, AddressChoices: []contract.PublicAddress{}, Stop: true,
		},
		Networks: &contract.NetworkRules{Scope: "regional", Zones: []contract.NetworkZone{{ID: location, Name: "Nowhere", Locations: []string{location}}},
			Required: true, Subnets: true, SubnetPerZone: true, Range: contract.PrefixRange{Min: 8, Max: 29},
			SubnetRange: contract.PrefixRange{Min: 8, Max: 29}, Attach: "at_create"},
		Firewall:      contract.FirewallRules{Backend: "managed", AllowlistSSH: true, Attach: "server", OutboundRules: true},
		Volumes:       &contract.VolumeRules{Independent: true, OnlineExpand: true, MinGb: 1, StepGb: 1},
		Billing:       &contract.BillingRules{Currency: "EUR", Cycle: "hourly", StoppedServersBilled: true, MinimumHourly: "0.0050"},
		Locations:     []contract.KnownLocation{{ID: location, Zone: location, Region: "nowhere"}},
		DNS:           &contract.DNSRules{Labels: true},
		ObjectStorage: &contract.ObjectStorageRule{Provisioning: "full"},
	}
}

func check(ctx context.Context, conn *protocol.Connection, _ module.None) (contract.ConnectionReport, error) {
	c, err := open(conn)
	if err != nil {
		return contract.ConnectionReport{}, err
	}
	var account object
	if err := c.call(ctx, "GET", "account", nil, &account); err != nil {
		return contract.ConnectionReport{}, err
	}
	return contract.ConnectionReport{
		Account:     contract.Account{Fingerprint: "fake:" + account.ID, Label: account.Name, Kind: contract.AccountTrial},
		Unavailable: []contract.MissingMethod{}, Warnings: []contract.Warning{},
		Hosts:     []string{"api.fake.example"},
		Locations: []contract.Location{{ID: location, Name: "Nowhere", Zone: location, Region: "nowhere", Available: true}},
		Limits:    []contract.Limit{{Name: "servers", Max: 10}},
	}, nil
}

func eur(net string) *contract.Money { return &contract.Money{Net: net, Currency: "EUR"} }

func machines(_ context.Context, _ *protocol.Connection, _ contract.MachinesParams) (contract.MachinesResult, error) {
	yes := true
	return contract.MachinesResult{Machines: []contract.Machine{
		{ID: "small", Name: "small", VCPU: 2, MemoryGb: 4, Disk: contract.Disk{Gb: 40, Kind: "local"}, CPU: "shared", Architecture: contract.X86, ManagedFirewall: true,
			Offers: []contract.Offer{{Location: location, Hourly: eur("0.0050"), Monthly: eur("3.50"), Available: &yes, Orderable: true}}},
		{ID: "large", Name: "large", VCPU: 8, MemoryGb: 32, Disk: contract.Disk{Gb: 160, Kind: "local"}, CPU: "dedicated", Architecture: contract.X86, ManagedFirewall: true,
			Offers: []contract.Offer{{Location: location, Hourly: eur("0.0900"), Orderable: false, Reason: "This trial account cannot order it."}}},
	}}, nil
}

func prices(context.Context, *protocol.Connection, contract.PricesParams) (contract.PricesResult, error) {
	return contract.PricesResult{VATRate: "22", VolumePerGbMonth: eur("0.04"), AddressPerHour: eur("0.001")}, nil
}

// read answers a method that looks one thing up.
func read[R any](kind string, to func(object) R) protocol.Handler {
	return module.Answer(func(ctx context.Context, conn *protocol.Connection, p contract.RefParams) (R, error) {
		var zero R
		c, err := open(conn)
		if err != nil {
			return zero, err
		}
		o, err := c.get(ctx, kind, p.Ref.ID)
		if err != nil {
			return zero, err
		}
		return to(o), nil
	})
}

func all(ctx context.Context, conn *protocol.Connection, kind string, labels contract.Labels) ([]object, error) {
	c, err := open(conn)
	if err != nil {
		return nil, err
	}
	found, err := c.list(ctx, kind)
	return matching(found, labels), err
}

func listServers(ctx context.Context, conn *protocol.Connection, p contract.ListParams) (contract.ServersResult, error) {
	found, err := all(ctx, conn, servers, p.Labels)
	return contract.ServersResult{Servers: convert(found, toServer)}, err
}

func toServer(o object) contract.Server {
	status := contract.ServerCreating
	if o.Status == "active" {
		status = contract.ServerRunning
		if o.text("power") == "off" {
			status = contract.ServerStopped
		}
	}
	s := contract.Server{Ref: contract.Ref{ID: o.ID, Location: o.text("location")}, Name: o.Name, Machine: o.text("machine"),
		Zone: o.text("zone"), Architecture: contract.X86, Status: status, ProviderStatus: o.Status, Rescue: o.text("rescue") == "yes",
		Addresses: contract.Addresses{Public4: o.text("publicIp"), Public4Survives: true, Private: []contract.PrivateAddress{}},
		Labels:    labelsOf(o), InitialUser: "root", CreatedAt: o.CreatedAt, Volumes: []contract.AttachedVolume{}}
	if n := o.text("network"); n != "" {
		s.Addresses.Private = append(s.Addresses.Private, contract.PrivateAddress{Network: n, IP: o.text("privateIp")})
	}
	return s
}

func labelsOf(o object) contract.Labels {
	if o.Labels == nil {
		return contract.Labels{}
	}
	return o.Labels
}

func device(id string) string { return "/dev/disk/by-id/fake-" + id }

func toVolume(o object) contract.Volume {
	v := contract.Volume{Ref: contract.Ref{ID: o.ID, Location: o.text("location")}, Name: o.Name, SizeGb: o.number("sizeGb"),
		Server: o.text("server"), Labels: labelsOf(o), CreatedAt: o.CreatedAt}
	if v.Server != "" {
		v.Device = device(o.ID)
	}
	return v
}

func listVolumes(ctx context.Context, conn *protocol.Connection, p contract.ListParams) (contract.VolumesResult, error) {
	found, err := all(ctx, conn, volumes, p.Labels)
	return contract.VolumesResult{Volumes: convert(found, toVolume)}, err
}

var expand = change(volumes, func(p contract.ExpandVolumeParams) contract.Ref { return p.Ref },
	func(p contract.ExpandVolumeParams) map[string]any { return map[string]any{"sizeGb": p.SizeGb} }, toVolume)

var detach = change(volumes, func(p contract.RefParams) contract.Ref { return p.Ref },
	func(contract.RefParams) map[string]any { return map[string]any{"server": ""} }, toVolume)

func toKey(o object) contract.SSHKey {
	return contract.SSHKey{Ref: contract.Ref{ID: o.ID}, Name: o.Name, PublicKey: o.text("publicKey"), Labels: labelsOf(o)}
}

func listKeys(ctx context.Context, conn *protocol.Connection, _ module.None) (contract.SSHKeysResult, error) {
	found, err := all(ctx, conn, keys, nil)
	return contract.SSHKeysResult{Keys: convert(found, toKey)}, err
}

func ensureKey(ctx context.Context, conn *protocol.Connection, p contract.EnsureSSHKeyParams) (contract.EnsureSSHKeyResult, error) {
	c, err := open(conn)
	if err != nil {
		return contract.EnsureSSHKeyResult{}, err
	}
	found, err := c.list(ctx, keys)
	if err != nil {
		return contract.EnsureSSHKeyResult{}, err
	}
	for _, o := range found {
		if o.text("publicKey") == p.PublicKey {
			return contract.EnsureSSHKeyResult{Key: toKey(o)}, nil
		}
	}
	o, err := c.create(ctx, keys, object{Name: p.Name, Labels: p.Labels, Props: map[string]any{"publicKey": p.PublicKey}})
	return contract.EnsureSSHKeyResult{Key: toKey(o), Created: true}, err
}

func deleteKey(ctx context.Context, conn *protocol.Connection, p contract.RefParams) (module.None, error) {
	return module.None{}, forget(ctx, conn, keys, p.Ref.ID)
}

func forget(ctx context.Context, conn *protocol.Connection, kind, id string) error {
	c, err := open(conn)
	if err != nil {
		return err
	}
	if err = c.remove(ctx, kind, id); protocol.Is(err, protocol.NotFound) {
		return nil
	}
	return err
}

func storageLocations(context.Context, *protocol.Connection, module.None) (contract.StorageLocationsResult, error) {
	return contract.StorageLocationsResult{Locations: []contract.StorageLocation{{ID: location, Name: "Nowhere", Endpoint: "https://s3.example.com"}}}, nil
}

var revokeKey = flow("read", map[string]steps.Step[contract.RevokeKeyParams, none]{
	"read": func(_ context.Context, op *steps.Op[contract.RevokeKeyParams, none]) (steps.Next, error) {
		op.Resources = op.Params.Resources
		return steps.Go("do"), nil
	},
	"do": drain[contract.RevokeKeyParams, none],
})

func console(ctx context.Context, conn *protocol.Connection, p contract.ConsoleParams) (contract.ConsoleOutput, error) {
	c, err := open(conn)
	if err != nil {
		return contract.ConsoleOutput{}, err
	}
	o, err := c.get(ctx, servers, p.Ref.ID)
	return contract.ConsoleOutput{Text: strings.TrimSpace(o.Name + " login:")}, err
}

func consoleURL(_ context.Context, _ *protocol.Connection, p contract.RefParams) (contract.ConsoleURL, error) {
	return contract.ConsoleURL{URL: "https://console.example.com/" + p.Ref.ID}, nil
}

func rescue(enter bool) protocol.Handler {
	return one(func(ctx context.Context, c client, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		value := "no"
		if enter {
			value = "yes"
		}
		if err := c.patch(ctx, servers, op.Params.Ref.ID, object{Props: map[string]any{"rescue": value}}); err != nil {
			return steps.Next{}, err
		}
		if !enter {
			return steps.Finish(nil), nil
		}
		return steps.Finish(contract.RescueResult{System: "Debian 12", InitialUser: "root"}), nil
	})
}

func traffic(context.Context, *protocol.Connection, contract.RefParams) (contract.Traffic, error) {
	now := time.Now().UTC()
	return contract.Traffic{OutboundBytes: 1 << 30, InboundBytes: 1 << 20, IncludedBytes: 20 << 40,
		From: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), To: now}, nil
}

func findResources(ctx context.Context, conn *protocol.Connection, p contract.FindParams) (contract.FindResult, error) {
	out := contract.FindResult{Resources: []contract.Resource{}}
	if p.Installation == "" {
		return out, protocol.Invalid("installation", "Say which installation of Flui to look for.")
	}
	labels := contract.Labels{contract.LabelInstallation: p.Installation}
	if p.Key != "" {
		labels[contract.LabelKey] = p.Key
	}
	for _, t := range order {
		found, err := all(ctx, conn, kinds[t], labels)
		if err != nil {
			return out, err
		}
		for _, o := range found {
			out.Resources = append(out.Resources, *resource(t, o))
		}
	}
	return out, nil
}

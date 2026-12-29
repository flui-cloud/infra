package google

import (
	"cmp"
	"context"
	"strings"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

const initialUser = "ubuntu"

var statuses = map[string]contract.ServerStatus{
	"PENDING": contract.ServerCreating, "PROVISIONING": contract.ServerCreating, "STAGING": contract.ServerCreating, "RUNNING": contract.ServerRunning,
	"PENDING_STOP": contract.ServerStopping, "STOPPING": contract.ServerStopping, "SUSPENDING": contract.ServerStopping,
	"SUSPENDED": contract.ServerStopped, "TERMINATED": contract.ServerStopped, "REPAIRING": contract.ServerFailed, "DEPROVISIONING": contract.ServerDeleting,
}

// scene is what stands around the servers: they name it by links, and Flui
// knows it by id.
type scene struct {
	disks    map[string]*compute.Disk
	networks map[string]string
	fixed    map[string]bool
}

func (a account) scene(ctx context.Context) (scene, error) {
	var disks []*compute.Disk
	var networks []*compute.Network
	var addresses []*compute.Address
	err := module.Together(ctx, module.Into(&disks, a.disks), module.Into(&networks, a.networks), module.Into(&addresses, a.addresses))
	out := scene{disks: map[string]*compute.Disk{}, networks: map[string]string{}, fixed: map[string]bool{}}
	for _, d := range disks {
		out.disks[path(d.SelfLink)] = d
	}
	for _, n := range networks {
		out.networks[path(n.SelfLink)] = digits(n.Id)
	}
	for _, at := range addresses {
		out.fixed[at.Address] = true
	}
	return out, err
}

func toServer(i *compute.Instance, around scene) contract.Server {
	t := ofServer(i)
	out := contract.Server{Ref: t.ref(), Name: t.title, Machine: last(i.MachineType), Zone: t.zone, Architecture: architecture(last(i.MachineType)),
		Status: cmp.Or(statuses[i.Status], contract.ServerUnknown), ProviderStatus: i.Status, StatusReason: i.StatusMessage,
		Addresses: contract.Addresses{Private: []contract.PrivateAddress{}}, Labels: t.shown(), InitialUser: initialUser, CreatedAt: &t.made, Volumes: []contract.AttachedVolume{}}
	if w := way(i); w != nil {
		out.Addresses.Public4, out.Addresses.Public4Survives = w.NatIP, around.fixed[w.NatIP] && w.NatIP != ""
	}
	for _, nic := range i.NetworkInterfaces {
		if nic.NetworkIP != "" {
			out.Addresses.Private = append(out.Addresses.Private, contract.PrivateAddress{Network: around.networks[path(nic.Network)], IP: nic.NetworkIP})
		}
	}
	for _, joined := range i.Disks {
		if joined.Boot {
			continue
		}
		if d := around.disks[path(joined.Source)]; d != nil {
			v := ofDisk(d)
			out.Volumes = append(out.Volumes, contract.AttachedVolume{Ref: v.ref(), Role: v.labels[contract.LabelRole], Device: device(cmp.Or(joined.DeviceName, d.Name)), SizeGb: int(d.SizeGb)})
		}
	}
	return out
}

// architecture is said by the family: a server does not carry it.
func architecture(machine string) contract.Architecture {
	switch family(machine) {
	case "t2a", "c4a", "n4a":
		return contract.ARM
	}
	return contract.X86
}

func family(machine string) string {
	before, _, _ := strings.Cut(machine, "-")
	return before
}

func listServers(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.ServersResult, error) {
	out := contract.ServersResult{Servers: []contract.Server{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	var all []*compute.Instance
	var around scene
	err = module.Together(ctx, module.Into(&all, a.servers), func(ctx context.Context) (err error) {
		around, err = a.scene(ctx)
		return err
	})
	for _, i := range all {
		if err == nil && ofServer(i).carries(p.Labels) {
			out.Servers = append(out.Servers, toServer(i, around))
		}
	}
	return out, err
}

func (a account) fullServer(ctx context.Context, i *compute.Instance) (contract.Server, error) {
	around, err := a.scene(ctx)
	return toServer(i, around), err
}

func getServer(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Server, error) {
	a, err := open(c)
	if err != nil {
		return contract.Server{}, err
	}
	i, err := byID(ctx, p.Ref, "server", a.servers, ofServer)
	if err != nil {
		return contract.Server{}, err
	}
	return a.fullServer(ctx, i)
}

func console(ctx context.Context, c *protocol.Connection, p contract.ConsoleParams) (contract.ConsoleOutput, error) {
	var out contract.ConsoleOutput
	a, err := open(c)
	if err != nil {
		return out, err
	}
	i, err := byID(ctx, p.Ref, "server", a.servers, ofServer)
	if err != nil {
		return out, err
	}
	printed, err := a.Instances.GetSerialPortOutput(a.project, last(i.Zone), digits(i.Id)).Context(ctx).Do()
	if err != nil {
		return out, said(err)
	}
	lines := strings.Split(strings.TrimRight(printed.Contents, "\r\n"), "\n")
	keep := p.Lines
	if keep <= 0 {
		keep = 200
	}
	out.Text = strings.ToValidUTF8(strings.Join(lines[max(0, len(lines)-keep):], "\n"), "")
	return out, nil
}

// network finds the network a server is asked to be in, and its parts.
func (a account) network(ctx context.Context, ref contract.Ref) (*compute.Network, []*compute.Subnetwork, error) {
	n, err := byID(ctx, ref, "network", a.networks, ofNetwork)
	if protocol.Is(err, protocol.NotFound) {
		_, id := module.Split(ref)
		return nil, nil, protocol.Invalid("networks", "There is no network %s at Google Cloud.", id)
	}
	if err != nil {
		return nil, nil, err
	}
	all, err := a.subnets(ctx)
	return n, parts(n, all), err
}

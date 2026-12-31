package vultr

import (
	"context"
	"net/http"
	"time"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// nowhere is the address of a server that has none yet.
const nowhere = "0.0.0.0"

func (a account) instances(ctx context.Context) ([]govultr.Instance, error) {
	return every(ctx, a.Instance.List)
}

func (a account) instance(ctx context.Context, id string) (*govultr.Instance, error) {
	return one(ctx, id, "server", a.Instance.Get)
}

// busyWith are the states in which a server is still being made or changed,
// whatever its power says.
var busyWith = map[string]bool{"none": true, "locked": true, "installingbooting": true}

func status(i *govultr.Instance) contract.ServerStatus {
	switch {
	case i.Status == "pending":
		return contract.ServerCreating
	case i.Status == "resizing":
		return contract.ServerRebuilding
	case i.Status == "suspended":
		return contract.ServerStopped
	case i.Status != "active":
		return contract.ServerUnknown
	case i.PowerStatus == "stopped" && !busyWith[i.ServerStatus]:
		return contract.ServerStopped
	case busyWith[i.ServerStatus]:
		return contract.ServerCreating
	case i.PowerStatus == "running":
		return contract.ServerRunning
	}
	return contract.ServerUnknown
}

func known4(ip string) string {
	if ip == nowhere {
		return ""
	}
	return ip
}

func toServer(i *govultr.Instance, blocks []govultr.BlockStorage) contract.Server {
	out := contract.Server{Ref: at(i.ID, i.Region), Name: i.Label, Machine: i.Plan, Zone: i.Region, Architecture: contract.X86, Status: status(i),
		ProviderStatus: i.Status + "/" + i.PowerStatus + "/" + i.ServerStatus, StatusReason: i.LockReason,
		Addresses: contract.Addresses{Public4: known4(i.MainIP), Public4Survives: true, Public6: i.V6MainIP, Private: []contract.PrivateAddress{}},
		Labels:    untagged(i.Tags), InitialUser: initialUser, CreatedAt: moment(i.DateCreated), Volumes: []contract.AttachedVolume{}}
	// Flui puts a server in one network, and this is its address there.
	if i.InternalIP != "" && len(i.VPCs) > 0 {
		out.Addresses.Private = append(out.Addresses.Private, contract.PrivateAddress{Network: i.VPCs[0].ID, IP: i.InternalIP})
	}
	for _, b := range blocks {
		if b.AttachedToInstance == i.ID {
			_, labels := marked(b.Label)
			out.Volumes = append(out.Volumes, contract.AttachedVolume{Ref: at(b.ID, b.Region), Role: labels[contract.LabelRole], Device: device(b.MountID), SizeGb: b.SizeGB})
		}
	}
	return out
}

func listServers(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.ServersResult, error) {
	out := contract.ServersResult{Servers: []contract.Server{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := a.instances(ctx)
	if err != nil {
		return out, err
	}
	blocks, err := a.blocks(ctx)
	for _, i := range found {
		if s := toServer(&i, blocks); module.Has(s.Labels, p.Labels) {
			out.Servers = append(out.Servers, s)
		}
	}
	return out, err
}

func readServer(ctx context.Context, c *protocol.Connection, ref contract.Ref) (account, *govultr.Instance, error) {
	a, err := open(c)
	if err != nil {
		return a, nil, err
	}
	_, id := module.Split(ref)
	i, err := a.instance(ctx, id)
	return a, i, err
}

func getServer(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Server, error) {
	a, i, err := readServer(ctx, c, p.Ref)
	if err != nil {
		return contract.Server{}, err
	}
	blocks, err := a.blocks(ctx)
	return toServer(i, blocks), err
}

func consoleURL(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.ConsoleURL, error) {
	_, i, err := readServer(ctx, c, p.Ref)
	if err != nil {
		return contract.ConsoleURL{}, err
	}
	return contract.ConsoleURL{URL: i.KVM}, nil
}

// included is what a plan sends in a month at no extra cost. The server has a
// figure of its own, whose unit Vultr does not document; the plan's is in GB.
func included(plans []govultr.Plan, id string) int64 {
	for _, p := range plans {
		if p.ID == id {
			return int64(p.Bandwidth) << 30
		}
	}
	return 0
}

// traffic adds up the days of this month, which Vultr keeps one by one.
func traffic(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Traffic, error) {
	a, i, err := readServer(ctx, c, p.Ref)
	if err != nil {
		return contract.Traffic{}, err
	}
	days, err := asked(ctx, func(ctx context.Context) (*govultr.Bandwidth, *http.Response, error) {
		return a.Instance.GetBandwidth(ctx, i.ID)
	})
	if err != nil {
		return contract.Traffic{}, err
	}
	plans, _, err := a.plans(ctx)
	if err != nil {
		return contract.Traffic{}, err
	}
	now := time.Now().UTC().Truncate(time.Second)
	out := contract.Traffic{IncludedBytes: included(plans, i.Plan), From: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), To: now}
	month := now.Format("2006-01-")
	for day, moved := range days.Bandwidth {
		if len(day) >= len(month) && day[:len(month)] == month {
			out.InboundBytes += moved.IncomingBytes
			out.OutboundBytes += moved.OutgoingBytes
		}
	}
	return out, nil
}

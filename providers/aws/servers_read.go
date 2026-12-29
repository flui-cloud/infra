package aws

import (
	"context"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

var statuses = map[string]contract.ServerStatus{
	"pending": contract.ServerCreating, "running": contract.ServerRunning, "shutting-down": contract.ServerDeleting,
	"stopping": contract.ServerStopping, "stopped": contract.ServerStopped,
}

func toServer(i aws.Instance) contract.Server {
	made := i.Launched
	out := contract.Server{Ref: contract.Ref{ID: i.ID, Location: regionOf(i.Zone)}, Name: i.Tags.Map()[nameTag], Machine: i.Type, Zone: i.Zone,
		Architecture: architecture(i.Arch), Status: statuses[i.State], ProviderStatus: i.State, StatusReason: i.Reason,
		Addresses: contract.Addresses{Public4: i.Public, Private: []contract.PrivateAddress{}},
		Labels:    labels(i.Tags), InitialUser: "ubuntu", CreatedAt: &made, Volumes: []contract.AttachedVolume{}}
	if out.Status == "" {
		out.Status = contract.ServerUnknown
	}
	for _, owner := range i.Owners {
		out.Addresses.Public4Survives = out.Addresses.Public4Survives || owner != "amazon" && owner != ""
	}
	if i.Private != "" {
		out.Addresses.Private = append(out.Addresses.Private, contract.PrivateAddress{Network: i.Network, IP: i.Private})
	}
	if len(i.IPv6) > 0 {
		out.Addresses.Public6 = i.IPv6[0]
	}
	for _, d := range i.Disks {
		if d.Device != i.Root && d.Volume != "" {
			out.Volumes = append(out.Volumes, contract.AttachedVolume{Ref: contract.Ref{ID: d.Volume, Location: out.Location}, Device: device(d.Volume)})
		}
	}
	return out
}

func architecture(name string) contract.Architecture {
	if name == "arm64" {
		return contract.ARM
	}
	return contract.X86
}

func listServers(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.ServersResult, error) {
	found, err := inAll(ctx, c, func(ctx context.Context, r aws.EC2Region) ([]aws.Instance, error) {
		return r.Instances(ctx, aws.Tagged(p.Labels)...)
	})
	out := contract.ServersResult{Servers: []contract.Server{}}
	for _, i := range found {
		out.Servers = append(out.Servers, toServer(i))
	}
	return out, err
}

func readServer(ctx context.Context, c *protocol.Connection, ref contract.Ref) (aws.Instance, aws.EC2Region, error) {
	a, err := open(c)
	if err != nil {
		return aws.Instance{}, aws.EC2Region{}, err
	}
	i, r, err := where(ctx, a, ref, instance)
	if err == nil && r.Name == "" {
		err = missing("server")
	}
	return i, r, err
}

func getServer(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Server, error) {
	i, r, err := readServer(ctx, c, p.Ref)
	if err != nil {
		return contract.Server{}, err
	}
	out := toServer(i)
	if len(out.Volumes) == 0 {
		return out, nil
	}
	joined, err := r.Volumes(ctx, aws.Where("attachment.instance-id", i.ID))
	for n := range out.Volumes {
		for _, v := range joined {
			if v.ID == out.Volumes[n].ID {
				out.Volumes[n].SizeGb, out.Volumes[n].Role = v.Size, v.Tags.Map()[contract.LabelRole]
			}
		}
	}
	return out, err
}

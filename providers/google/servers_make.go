package google

import (
	"cmp"
	"context"
	"strings"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/steps"
)

// addressName is one nobody else can want, because addresses share theirs
// with nothing that has a name of its own.
func addressName(op *creation) string {
	return named(op.Params.Name, maxName-9) + "-" + hash(op.Installation+"\n"+op.Key, 8)
}

func makeAddress(ctx context.Context, a account, op *creation) (steps.Next, error) {
	if op.Params.PublicAddress != contract.FixedAddress {
		return steps.Go("volumes"), nil
	}
	name, region := addressName(op), op.State.Region
	text, err := described(op.Params.Name, op.Labels(addressRole, op.Params.Labels))
	if err != nil {
		return steps.Next{}, err
	}
	wait, err := create(ctx, op, making{kind: contract.TypeAddress, role: addressRole, title: op.Params.Name, name: name, place: region, doing: "Reserving the address",
		get: func(ctx context.Context) (thing, error) {
			at, err := a.Addresses.Get(a.project, region, name).Context(ctx).Do()
			if err != nil {
				return thing{}, said(err)
			}
			return ofAddress(at), nil
		},
		ask: func(ctx context.Context) (*compute.Operation, error) {
			return a.Addresses.Insert(a.project, region, &compute.Address{Name: name, Description: text, AddressType: "EXTERNAL"}).Context(ctx).Do()
		}})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("volumes"), nil
}

func (a account) theVolume(op *creation, v contract.VolumeToCreate) making {
	zone, name := op.State.Zone, named(v.Name, maxName)
	return making{kind: contract.TypeVolume, role: v.Role, title: v.Name, name: name, place: op.State.Region, doing: "Preparing the volumes",
		get: func(ctx context.Context) (thing, error) {
			d, err := a.Disks.Get(a.project, zone, name).Context(ctx).Do()
			if err != nil {
				return thing{}, said(err)
			}
			return ofDisk(d), nil
		},
		ask: func(ctx context.Context) (*compute.Operation, error) {
			labels := op.Labels(v.Role, v.Labels)
			text, err := described(v.Name, labels)
			if err != nil {
				return nil, err
			}
			return a.Disks.Insert(a.project, zone, &compute.Disk{Name: name, Description: text, SizeGb: int64(v.SizeGb), Labels: billed(labels),
				Type: a.zonal(zone, "diskTypes", op.State.Disk)}).Context(ctx).Do()
		}}
}

func makeVolume(ctx context.Context, a account, op *creation) (steps.Next, error) {
	if op.State.Index >= len(op.Params.Volumes) {
		return steps.Go("server"), nil
	}
	wait, err := create(ctx, op, a.theVolume(op, op.Params.Volumes[op.State.Index]))
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	op.State.Index++
	return steps.Go("volumes"), nil
}

func (a account) theServer(op *creation) making {
	zone, name := op.State.Zone, named(op.Params.Name, maxName)
	return making{kind: contract.TypeServer, role: mainRole, title: op.Params.Name, name: name, place: op.State.Region, doing: "Making the server",
		get: func(ctx context.Context) (thing, error) {
			i, err := a.Instances.Get(a.project, zone, name).Context(ctx).Do()
			if err != nil {
				return thing{}, said(err)
			}
			return ofServer(i), nil
		},
		ask: func(ctx context.Context) (*compute.Operation, error) {
			order, err := a.order(ctx, op, name)
			if err != nil {
				return nil, err
			}
			return a.Instances.Insert(a.project, zone, order).Context(ctx).Do()
		}}
}

func makeServer(ctx context.Context, a account, op *creation) (steps.Next, error) {
	wait, err := create(ctx, op, a.theServer(op))
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("owner"), nil
}

// order is what Google is asked for.
func (a account) order(ctx context.Context, op *creation, name string) (*compute.Instance, error) {
	p, st := &op.Params, &op.State
	labels := op.Labels(mainRole, p.Labels)
	text, err := described(p.Name, labels)
	if err != nil {
		return nil, err
	}
	tags, err := a.tags(ctx, p.Firewalls, nil)
	if err != nil {
		return nil, err
	}
	nic := &compute.NetworkInterface{Subnetwork: "projects/" + st.Subnet}
	if p.PublicAddress != contract.NoAddress {
		w := &compute.AccessConfig{Type: "ONE_TO_ONE_NAT", Name: outside}
		if p.PublicAddress == contract.FixedAddress {
			at, err := a.Addresses.Get(a.project, st.Region, addressName(op)).Context(ctx).Do()
			if err != nil {
				return nil, said(err)
			}
			w.NatIP = at.Address
		}
		nic.AccessConfigs = []*compute.AccessConfig{w}
	}
	disks := []*compute.AttachedDisk{{Boot: true, AutoDelete: true, InitializeParams: &compute.AttachedDiskInitializeParams{SourceImage: "projects/" + st.Image,
		DiskSizeGb: int64(cmp.Or(p.DiskGb, defaultDisk)), DiskType: a.zonal(st.Zone, "diskTypes", st.Disk), Labels: billed(labels)}}}
	for _, v := range p.Volumes {
		disk := named(v.Name, maxName)
		disks = append(disks, &compute.AttachedDisk{Source: a.zonal(st.Zone, "disks", disk), DeviceName: disk})
	}
	return &compute.Instance{Name: name, Description: text, MachineType: "zones/" + st.Zone + "/machineTypes/" + p.Machine, Labels: billed(labels),
		Tags: &compute.Tags{Items: tags}, NetworkInterfaces: []*compute.NetworkInterface{nic}, Disks: disks, Metadata: &compute.Metadata{Items: told(p)}}, nil
}

// told is what a server reads about itself when it starts. The keys of the
// project and the ones people have in Google's own sign-in stay out: only
// Flui's open the server.
func told(p *contract.CreateServerParams) []*compute.MetadataItems {
	out := []*compute.MetadataItems{{Key: "enable-oslogin", Value: new("FALSE")}, {Key: "block-project-ssh-keys", Value: new("TRUE")}}
	keys := []string{}
	for _, k := range p.SSHKeys {
		if k.PublicKey != "" {
			keys = append(keys, initialUser+":"+strings.TrimSpace(k.PublicKey))
		}
	}
	if len(keys) > 0 {
		out = append(out, &compute.MetadataItems{Key: "ssh-keys", Value: new(strings.Join(keys, "\n"))})
	}
	if p.Bootstrap != nil && p.Bootstrap.Script != "" {
		out = append(out, &compute.MetadataItems{Key: "user-data", Value: &p.Bootstrap.Script})
	}
	return out
}

func nameOwner(ctx context.Context, a account, op *creation) (steps.Next, error) {
	fixed, server := op.Resource(contract.TypeAddress, addressRole), op.Resource(contract.TypeServer, mainRole)
	if fixed == nil {
		return steps.Go("result"), nil
	}
	at, err := byID(ctx, fixed.Ref, "fixed address", a.addresses, ofAddress)
	if err != nil {
		return early(op, steps.Next{}, err, fixed)
	}
	if at.Labels[serverLabel] == server.ID {
		return steps.Go("result"), nil
	}
	return working(op, "Reserving the address"), a.owned(ctx, &op.State, at, server.ID)
}

func result(ctx context.Context, a account, op *creation) (steps.Next, error) {
	server := op.Resource(contract.TypeServer, mainRole)
	i, err := byID(ctx, server.Ref, "server", a.servers, ofServer)
	if err != nil {
		return early(op, steps.Next{}, err, server)
	}
	if i.Status != "RUNNING" || op.Params.PublicAddress != contract.NoAddress && (way(i) == nil || way(i).NatIP == "") {
		return waiting("Waiting for the server to start"), nil
	}
	out, err := a.fullServer(ctx, i)
	if err == nil && len(out.Volumes) < len(op.Params.Volumes) {
		return waiting("Waiting for the volumes"), nil
	}
	return steps.Finish(out), err
}

package oracle

import (
	"cmp"
	"context"
	"slices"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// zoneName is a zone as this account has to call it.
func (a account) zoneName(ctx context.Context, region, zone string) (string, error) {
	all, err := a.opened(ctx)
	if err != nil {
		return "", err
	}
	for _, o := range all {
		if o.name == region && o.zones[zone] != "" {
			return o.zones[zone], nil
		}
	}
	return "", protocol.Invalid("zone", "This account of Oracle Cloud has no zone %s.", zone)
}

func (r region) theServer(op *creation, a account) making {
	return making{kind: contract.TypeServer, role: mainRole, name: op.Params.Name, more: op.Params.Labels, list: things(r.servers, r.ofServer),
		ask: func(ctx context.Context, tags map[string]string) (thing, error) {
			order, err := r.order(ctx, a, op, tags)
			if err != nil {
				return thing{}, err
			}
			out, err := r.compute.LaunchInstance(ctx, core.LaunchInstanceRequest{OpcRetryToken: token(op, mainRole), LaunchInstanceDetails: order})
			return r.ofServer(out.Instance), err
		}}
}

func makeServer(ctx context.Context, a account, op *creation) (steps.Next, error) {
	r, err := a.in(op.State.Region)
	if err != nil {
		return steps.Next{}, err
	}
	_, wait, err := create(ctx, op, r.theServer(op, a))
	if st := &op.State; (protocol.Is(err, protocol.Capacity) || protocol.Is(err, protocol.Quota)) && len(st.Zones) > 0 {
		st.Zone, st.Zones = st.Zones[0], st.Zones[1:]
		return steps.Go("server"), nil
	}
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("address"), nil
}

// order is what Oracle is asked for.
func (r region) order(ctx context.Context, a account, op *creation, tags map[string]string) (core.LaunchInstanceDetails, error) {
	p, st := &op.Params, &op.State
	var out core.LaunchInstanceDetails
	zone, err := a.zoneName(ctx, st.Region, st.Zone)
	if err != nil {
		return out, err
	}
	m, err := sized(p.Machine)
	if err != nil {
		return out, err
	}
	told, err := metadata(p)
	if err != nil {
		return out, err
	}
	walls := []string{}
	for _, ref := range p.Firewalls {
		_, id := module.Split(ref)
		walls = append(walls, id)
	}
	return core.LaunchInstanceDetails{
		AvailabilityDomain: &zone, CompartmentId: &r.compartment, DisplayName: &p.Name, FreeformTags: tags, Metadata: told,
		Shape: &m.shape, ShapeConfig: &core.LaunchInstanceShapeConfigDetails{Ocpus: new(float32(m.cores())), MemoryInGBs: new(float32(m.memory))},
		SourceDetails: core.InstanceSourceViaImageDetails{ImageId: &st.Image, BootVolumeSizeInGBs: new(int64(cmp.Or(p.DiskGb, smallest)))},
		// The old way to read a server's metadata answers anybody on it.
		InstanceOptions: &core.InstanceOptions{AreLegacyImdsEndpointsDisabled: new(true)},
		CreateVnicDetails: &core.CreateVnicDetails{SubnetId: &st.Subnet, NsgIds: walls,
			AssignPublicIp: new(p.PublicAddress == "")},
	}, nil
}

// made is the server of this operation. One that Oracle took back is not there
// any more: it says so in no other way.
func made(ctx context.Context, a account, op *creation) (core.Instance, region, *steps.Next, error) {
	server := op.Resource(contract.TypeServer, mainRole)
	i, r, err := a.server(ctx, server.Ref)
	switch {
	case protocol.Is(err, protocol.NotFound) && op.Young(server, settle):
		return i, r, new(waiting("Waiting for Oracle Cloud to show the server")), nil
	case protocol.Is(err, protocol.NotFound), err == nil && i.LifecycleState == core.InstanceLifecycleStateTerminating:
		return i, r, nil, protocol.Errorf(protocol.Capacity, "Oracle Cloud took the server back while making it. It does so when there is no room for the machine: try later, or choose another size.")
	}
	return i, r, nil, err
}

// makeAddress reserves the fixed address straight for the server, as soon as
// this has somewhere to put it.
func makeAddress(ctx context.Context, a account, op *creation) (steps.Next, error) {
	if op.Params.PublicAddress != contract.FixedAddress {
		return steps.Go("running"), nil
	}
	i, r, wait, err := made(ctx, a, op)
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	inner, err := r.inner(ctx, i)
	if err != nil {
		return steps.Next{}, err
	}
	if inner == nil {
		return waiting("Waiting for the network of the server"), nil
	}
	made, wait, err := create(ctx, op, making{kind: contract.TypeAddress, role: addressRole, more: op.Params.Labels, list: things(r.addresses, r.ofAddress),
		ask: func(ctx context.Context, tags map[string]string) (thing, error) {
			tags[serverTag] = value(i.Id)
			out, err := r.network.CreatePublicIp(ctx, core.CreatePublicIpRequest{OpcRetryToken: token(op, addressRole), CreatePublicIpDetails: core.CreatePublicIpDetails{
				CompartmentId: &r.compartment, Lifetime: core.CreatePublicIpDetailsLifetimeReserved, DisplayName: &op.Params.Name, PrivateIpId: inner.Id, FreeformTags: tags}})
			return r.ofAddress(out.PublicIp), err
		}})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	at, r, err := a.address(ctx, made.Ref)
	if err != nil {
		return early(op, steps.Next{}, err, made)
	}
	// One made for a server that is gone, or that could not be put on this one,
	// is still to be put there.
	switch {
	case between(at):
	case at.FreeformTags[serverTag] != value(i.Id):
		err = r.owned(ctx, at, value(i.Id))
	case value(at.PrivateIpId) != value(inner.Id):
		err = r.put(ctx, at.Id, inner.Id)
	default:
		return steps.Go("running"), nil
	}
	return waiting("Giving the server its address"), err
}

func started(ctx context.Context, a account, op *creation) (steps.Next, error) {
	i, _, wait, err := made(ctx, a, op)
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	if i.LifecycleState != core.InstanceLifecycleStateRunning {
		return waiting("Waiting for the server to start"), nil
	}
	return steps.Go("volumes"), nil
}

func (r region) theVolume(op *creation, v contract.VolumeToCreate, zone string) making {
	return making{kind: contract.TypeVolume, role: v.Role, name: v.Name, more: v.Labels, list: things(r.volumes, r.ofVolume),
		ask: func(ctx context.Context, tags map[string]string) (thing, error) {
			out, err := r.storage.CreateVolume(ctx, core.CreateVolumeRequest{OpcRetryToken: token(op, "volume-"+v.Role), CreateVolumeDetails: core.CreateVolumeDetails{
				CompartmentId: &r.compartment, AvailabilityDomain: &zone, DisplayName: &v.Name, SizeInGBs: new(int64(v.SizeGb)), VpusPerGB: new(int64(units)), FreeformTags: tags}})
			return r.ofVolume(out.Volume), err
		}}
}

func makeVolume(ctx context.Context, a account, op *creation) (steps.Next, error) {
	if op.State.Index >= len(op.Params.Volumes) {
		return steps.Go("result"), nil
	}
	i, r, wait, err := made(ctx, a, op)
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	_, wait, err = create(ctx, op, r.theVolume(op, op.Params.Volumes[op.State.Index], value(i.AvailabilityDomain)))
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("attach"), nil
}

func attachVolume(ctx context.Context, a account, op *creation) (steps.Next, error) {
	wanted := op.Params.Volumes[op.State.Index]
	mine, server := op.Resource(contract.TypeVolume, wanted.Role), op.Resource(contract.TypeServer, mainRole)
	v, r, err := a.volume(ctx, mine.Ref)
	if err != nil {
		return early(op, steps.Next{}, err, mine)
	}
	joins, err := r.joins(ctx)
	if err != nil {
		return steps.Next{}, err
	}
	at := slices.IndexFunc(joins, func(j core.VolumeAttachment) bool { return value(j.GetVolumeId()) == mine.ID })
	switch {
	case at >= 0 && value(joins[at].GetInstanceId()) != server.ID:
		return steps.Next{}, protocol.Errorf(protocol.Conflict, "The volume %s went to another server.", wanted.Name)
	case at >= 0 && joins[at].GetLifecycleState() == core.VolumeAttachmentLifecycleStateAttached:
		op.State.Index++
		return steps.Go("volumes"), nil
	case at < 0 && v.LifecycleState == core.VolumeLifecycleStateAvailable:
		_, err := r.compute.AttachVolume(ctx, core.AttachVolumeRequest{OpcRetryToken: token(op, "attach-"+wanted.Role), AttachVolumeDetails: core.AttachParavirtualizedVolumeDetails{
			InstanceId: &server.ID, VolumeId: &mine.ID, Device: new(device(op.State.Index))}})
		if err != nil {
			return steps.Next{}, said(err)
		}
	}
	return waiting("Preparing the volumes"), nil
}

func result(ctx context.Context, a account, op *creation) (steps.Next, error) {
	i, r, wait, err := made(ctx, a, op)
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	out, err := r.fullServer(ctx, i)
	if err == nil && (op.Params.PublicAddress != contract.NoAddress && out.Addresses.Public4 == "" || len(out.Volumes) < len(op.Params.Volumes)) {
		return waiting("Waiting for the server"), nil
	}
	return steps.Finish(out), err
}

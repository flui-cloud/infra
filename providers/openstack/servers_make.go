package openstack

import (
	"context"
	"regexp"
	"slices"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

var noRoom = regexp.MustCompile(`(?i)no valid host|insufficient (compute )?resources`)

var createServer = flow("prepare", map[string]action[contract.CreateServerParams, serverState]{
	"prepare":       prepare,
	"key":           keyForServer,
	"root":          makeRoot,
	"root-ready":    waitRoot,
	"server":        makeServer,
	"active":        waitActive,
	"door":          openPorts,
	"address":       giveAddress,
	"address-label": labelAddress,
	"volumes":       makeVolume,
	volumeReady:     waitVolume,
	"volume-attach": attachVolume,
	"result":        result,
})

func keyForServer(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	for _, k := range op.Params.SSHKeys {
		if _, err := a.ensureIn(ctx, op.State.Region, k.Name, k.PublicKey); err != nil {
			return steps.Next{}, err
		}
	}
	if op.State.Root > 0 {
		return steps.Go("root"), nil
	}
	return steps.Go("server"), nil
}

// makeRoot makes the disk of the system before the server. Left to the compute
// service, it would carry no label, and nobody would find it again after a
// failure.
func makeRoot(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	st, name := &op.State, op.Params.Name+"-system"
	_, wait, err := op.Create(ctx, steps.Creation{
		Type: contract.TypeVolume, Role: rootRole, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			return a.findVolume(ctx, st.Region, mine(op, rootRole), name)
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			zone, err := a.storageZone(ctx, st.Region, st.Zone)
			if err != nil {
				return nil, err
			}
			v, err := a.CreateSystemVolume(ctx, st.Region, name, st.Root, st.Image, zone, op.Labels(rootRole, op.Params.Labels))
			return made(v, err, st.Region, ofVolume)
		},
	})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("root-ready"), nil
}

func waitRoot(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	r := op.Resource(contract.TypeVolume, rootRole)
	v, err := a.Volume(ctx, op.State.Region, r.ID)
	if err != nil {
		return shown(op, r, err)
	}
	if failed(v) {
		return steps.Next{}, protocol.Errorf(protocol.InvalidRequest, "The cloud could not make the disk of the server.").From("status", v.Status)
	}
	// An operation that started over can find it on its server already.
	if v.Status == "available" || v.Status == joined {
		return steps.Go("server"), nil
	}
	return steps.Wait(pace, patient, "Preparing the disk of the server", tooSlow("The disk of the server was not ready in time.")), nil
}

func makeServer(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	st, p := &op.State, &op.Params
	_, wait, err := op.Create(ctx, steps.Creation{
		Type: contract.TypeServer, Role: mainRole, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			all, err := a.Servers(ctx, st.Region)
			if err != nil {
				return nil, err
			}
			return pick(all, mine(op, mainRole), p.Name, st.Region, ofServer)
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			id, err := a.CreateServer(ctx, st.Region, newServer(op))
			if err != nil {
				return nil, err
			}
			return &contract.Resource{Ref: contract.Ref{ID: id, Location: st.Region}, Name: p.Name}, nil
		},
	})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("active"), nil
}

func newServer(op *creation) cloud.NewServer {
	st, p := &op.State, &op.Params
	n := cloud.NewServer{Name: p.Name, Flavor: st.Flavor, Image: st.Image, Networks: st.Networks, Zone: st.Zone, Metadata: op.Labels(mainRole, p.Labels)}
	if st.Through == "" {
		// The first card is the one the server answers the internet with. With
		// two, its system has to know of both before it starts.
		n.Networks, n.ConfigDrive = append([]string{st.Public}, st.Networks...), true
	}
	if !st.Bare {
		n.Groups = doors(st.Doors)
	}
	if p.Bootstrap != nil {
		n.UserData = p.Bootstrap.Script
	}
	if len(p.SSHKeys) > 0 {
		n.KeyName = p.SSHKeys[0].Name
	}
	if r := op.Resource(contract.TypeVolume, rootRole); r != nil {
		n.Image, n.Disk = "", r.ID
	}
	return n
}

func doors(of map[string]string) []string {
	out := []string{}
	for _, id := range of {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// current reads the server being made. Without one and without an error, the
// cloud does not show it yet.
func current(ctx context.Context, a *account, op *creation) (*cloud.Server, error) {
	r := op.Resource(contract.TypeServer, mainRole)
	o, err := a.Server(ctx, op.State.Region, r.ID)
	if protocol.Is(err, protocol.NotFound) && op.Young(r, settle) {
		return nil, nil
	}
	if protocol.Is(err, protocol.NotFound) {
		return nil, protocol.Errorf(protocol.NotFound, "The server was deleted while it was being made.")
	}
	if err != nil {
		return nil, err
	}
	if o.Status == "ERROR" {
		return nil, broken(o, op.State.Region)
	}
	return &o, nil
}

func broken(o cloud.Server, region string) error {
	if noRoom.MatchString(o.Fault.Message) {
		return protocol.Errorf(protocol.Capacity, "This cloud has no room for this machine in %s right now. Try another machine or another location.", region).
			From("fault", o.Fault.Message)
	}
	e := protocol.Errorf(protocol.InvalidRequest, "The cloud could not build the server.")
	if o.Fault.Message != "" {
		e.Message += " It said: " + o.Fault.Message
	}
	return e.From("fault", o.Fault.Message)
}

func waitActive(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	o, err := current(ctx, a, op)
	if err != nil {
		return steps.Next{}, err
	}
	if o == nil || o.Status != "ACTIVE" {
		return steps.Wait(pace, patient, "Waiting for the server to start", tooSlow("The server did not start in time.")), nil
	}
	op.State.Zone = o.AvailabilityZone
	return steps.Go("door"), nil
}

// openPorts looks again at the ports: a cloud can leave out the group that was
// asked for with the server.
func openPorts(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	st, r := &op.State, op.Resource(contract.TypeServer, mainRole)
	if err := a.admit(ctx, st.Region, r.ID, st.Doors); err != nil {
		return steps.Next{}, err
	}
	if st.Through == "" {
		return steps.Go("volumes"), nil
	}
	return steps.Go("address"), nil
}

func result(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	o, err := current(ctx, a, op)
	if err != nil {
		return steps.Next{}, err
	}
	var server contract.Server
	if o != nil {
		if server, err = a.describe(ctx, op.State.Region, *o); err != nil {
			return steps.Next{}, err
		}
	}
	if o == nil || server.Addresses.Public4 == "" || len(server.Addresses.Private) == 0 || len(server.Volumes) < len(op.Params.Volumes) {
		return steps.Wait(pace, patient, "Waiting for the addresses of the server", tooSlow("The server got no address in time.")), nil
	}
	for i := range server.Volumes {
		for _, v := range op.Params.Volumes {
			if op.Resource(contract.TypeVolume, v.Role).ID == server.Volumes[i].ID {
				server.Volumes[i].Role, server.Volumes[i].SizeGb = v.Role, v.SizeGb
			}
		}
	}
	return steps.Finish(server), nil
}

// whereIsServer finds a server and its region. Without a region, it is nowhere.
func (a *account) whereIsServer(ctx context.Context, ref contract.Ref) (cloud.Server, string, error) {
	region, id := module.Split(ref)
	return module.Locate(ctx, module.Search(a.Regions(cloud.Compute), region), func(ctx context.Context, region string) (cloud.Server, error) {
		return a.Server(ctx, region, id)
	})
}

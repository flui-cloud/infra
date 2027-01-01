package openstack

import (
	"context"
	"slices"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// giveAddress takes a new public address for the server. One that is free
// already is somebody's choice, and is left alone.
func giveAddress(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	st, server := &op.State, op.Resource(contract.TypeServer, mainRole)
	port, err := a.portOn(ctx, st.Region, server.ID, st.Through)
	if err != nil {
		return steps.Next{}, err
	}
	if port == "" {
		return steps.Wait(pace, patient, "Waiting for the private network", tooSlow("The server did not join its network in time.")), nil
	}
	_, wait, err := op.Create(ctx, steps.Creation{
		Type: contract.TypeAddress, Role: mainRole, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) { return a.findAddress(ctx, op, port) },
		Create: func(ctx context.Context) (*contract.Resource, error) {
			line, err := a.addressText(op, server.ID)
			if err != nil {
				return nil, err
			}
			one, err := a.CreateAddress(ctx, st.Region, st.Public, port, line)
			return made(one, spent(err), st.Region, ofAddress)
		},
	})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	if !st.Describes {
		return steps.Go("address-label"), nil
	}
	return steps.Go("volumes"), nil
}

// findAddress is the one an earlier attempt took for the server.
func (a *account) findAddress(ctx context.Context, op *creation, port string) (*contract.Resource, error) {
	all, err := a.Addresses(ctx, op.State.Region)
	if err != nil {
		return nil, err
	}
	for _, one := range all {
		l, r := ofAddress(one, op.State.Region)
		if module.Has(l, mine(op, mainRole)) {
			return r, nil
		}
		if one.PortID != port {
			continue
		}
		// Where an address is marked in a second call, it is known by what it
		// points at.
		if !op.State.Describes && bare(one) {
			return r, nil
		}
		return nil, protocol.Errorf(protocol.Conflict, "Somebody gave the address %s to this server while Flui was making it. Take it off the server in the cloud, and try again.", one.FloatingIP)
	}
	return nil, nil
}

func addressMark(op *creation, server string) contract.Labels {
	l := op.Labels(mainRole, nil)
	l[labelServer] = server
	return l
}

func (a *account) addressText(op *creation, server string) (string, error) {
	if !op.State.Describes {
		return "", nil
	}
	t, err := text(true, "", addressMark(op, server))
	return t.Description, err
}

func labelAddress(ctx context.Context, a *account, op *creation) (steps.Next, error) {
	r := op.Resource(contract.TypeAddress, mainRole)
	err := a.TagAddress(ctx, op.State.Region, r.ID, toTags(addressMark(op, op.Resource(contract.TypeServer, mainRole).ID)))
	if err != nil {
		return shown(op, r, err)
	}
	return steps.Go("volumes"), nil
}

// portOn is the port a server has on a network.
func (a *account) portOn(ctx context.Context, region, server, network string) (string, error) {
	ports, err := a.PortsOf(ctx, region, server)
	for _, p := range ports {
		if p.NetworkID == network && len(p.FixedIPs) > 0 {
			return p.ID, err
		}
	}
	return "", err
}

// addressesOf are the ones Flui took for a server, also when it is gone.
func (a *account) addressesOf(ctx context.Context, region, server string) ([]cloud.Address, error) {
	all, err := orNone(a.Addresses)(ctx, region)
	out := []cloud.Address{}
	for _, one := range all {
		if l, _ := ofAddress(one, region); l[labelServer] == server && l[contract.LabelManagedBy] == contract.ManagedByFlui {
			out = append(out, one)
		}
	}
	return out, err
}

// stray is an address Flui took for a server and had no time to mark.
type stray struct {
	address cloud.Address
	server  cloud.Server
}

// bare is an address nobody wrote anything on.
func bare(one cloud.Address) bool { return one.Description == "" && len(one.Tags) == 0 }

// strays are only possible where an address is marked in a second call. One
// without a mark on a server of Flui's can also be somebody's own, put there
// later: it is Flui's only when it was made while the server was.
func (a *account) strays(ctx context.Context, region string) ([]stray, error) {
	all, err := orNone(a.Addresses)(ctx, region)
	if err != nil {
		return nil, err
	}
	owned, loose := unmarked(all, region)
	if len(loose) == 0 {
		return nil, nil
	}
	if describes, err := a.describes(ctx, region); err != nil || describes {
		return nil, err
	}
	var servers []cloud.Server
	var ports []cloud.GuardedPort
	err = module.Together(ctx,
		module.Into(&servers, func(ctx context.Context) ([]cloud.Server, error) { return a.Servers(ctx, region) }),
		module.Into(&ports, func(ctx context.Context) ([]cloud.GuardedPort, error) { return a.PortsOf(ctx, region, "") }))
	out := []stray{}
	for _, one := range loose {
		for _, o := range servers {
			behind := slices.ContainsFunc(ports, func(p cloud.GuardedPort) bool { return p.ID == one.PortID && p.DeviceID == o.ID })
			if behind && !owned[o.ID] && o.Metadata[contract.LabelManagedBy] == contract.ManagedByFlui && madeWith(one, o) {
				out = append(out, stray{one, o})
			}
		}
	}
	return out, err
}

// unmarked are the addresses in use nobody wrote anything on, next to the
// servers that have a marked one.
func unmarked(all []cloud.Address, region string) (map[string]bool, []cloud.Address) {
	owned, loose := map[string]bool{}, []cloud.Address{}
	for _, one := range all {
		l, _ := ofAddress(one, region)
		owned[l[labelServer]] = true
		if one.PortID != "" && bare(one) {
			loose = append(loose, one)
		}
	}
	return owned, loose
}

// madeWith tells whether an address was made while its server was.
func madeWith(one cloud.Address, o cloud.Server) bool {
	// Not every cloud tells when an address was made, but it was before now.
	made := one.CreatedAt
	if made.IsZero() {
		made = time.Now()
	}
	// The two clocks are of two services.
	after := made.Sub(o.Created)
	return after > -time.Minute && after < 2*patient
}

// claim marks the stray addresses of a server that is about to go. After that,
// nothing would say whose they were.
func (a *account) claim(ctx context.Context, region, server string) error {
	all, err := a.strays(ctx, region)
	for _, one := range all {
		if one.server.ID != server {
			continue
		}
		l := contract.Labels{labelServer: server}
		for _, k := range []string{contract.LabelManagedBy, contract.LabelInstallation, contract.LabelKey, contract.LabelRole} {
			l[k] = one.server.Metadata[k]
		}
		if err := a.TagAddress(ctx, region, one.address.ID, toTags(l)); err != nil {
			return err
		}
	}
	return err
}

// aside is a server that was deleted, on a cloud that keeps it for some days in
// case somebody wants it back. Its address, its disk and its network stay taken.
const aside = "SOFT_DELETED"

func leaving(o cloud.Server) bool {
	return status(o) == contract.ServerDeleting && (o.Status != aside || o.TaskState == "deleting")
}

// dropServer deletes a server, and makes sure its address is found afterwards.
func (a *account) dropServer(ctx context.Context, region string, o cloud.Server) error {
	if err := a.claim(ctx, region, o.ID); err != nil {
		return err
	}
	if o.Status == aside {
		return a.ForceDeleteServer(ctx, region, o.ID)
	}
	return a.DeleteServer(ctx, region, o.ID)
}

type goneState struct {
	Region string `json:"region,omitempty"`
	// Disks are the volumes the server started from.
	Disks []string `json:"disks,omitempty"`
}

// deleteServer takes along the public address and the disk of the system. The
// other volumes stay: Flui deletes them on their own when they have to go.
var deleteServer = flow("do", map[string]action[contract.RefParams, goneState]{
	"do": func(ctx context.Context, a *account, op *steps.Op[contract.RefParams, goneState]) (steps.Next, error) {
		o, region, err := a.whereIsServer(ctx, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if region == "" {
			return steps.Go("rest"), nil
		}
		if op.State.Region == "" {
			if op.State.Disks, err = a.rootsOf(ctx, region, o); err != nil {
				return steps.Next{}, err
			}
			op.State.Region = region
			return steps.Go("do"), nil
		}
		if !leaving(o) {
			if err := module.Gone(a.dropServer(ctx, region, o)); err != nil {
				return steps.Next{}, err
			}
		}
		return steps.Wait(pace, patient, "Deleting the server", tooSlow("The server was not deleted in time.")), nil
	},
	"rest": func(ctx context.Context, a *account, op *steps.Op[contract.RefParams, goneState]) (steps.Next, error) {
		region, id := module.Split(op.Params.Ref)
		if op.State.Region != "" {
			region = op.State.Region
		}
		left := false
		for _, region := range module.Search(a.Regions(cloud.Network), region) {
			all, err := a.addressesOf(ctx, region, id)
			if err != nil {
				return steps.Next{}, err
			}
			for _, one := range all {
				left = true
				if err := module.Gone(a.DeleteAddress(ctx, region, one.ID)); err != nil {
					return steps.Next{}, err
				}
			}
		}
		for _, disk := range op.State.Disks {
			v, err := a.Volume(ctx, op.State.Region, disk)
			if protocol.Is(err, protocol.NotFound) {
				continue
			}
			if err != nil {
				return steps.Next{}, err
			}
			left = true
			if v.Status == "available" || failed(v) {
				if err := module.Gone(a.DeleteVolume(ctx, op.State.Region, disk)); err != nil {
					return steps.Next{}, err
				}
			}
		}
		if left {
			return steps.Wait(pace, patient, "Giving back what the server had", tooSlow("The address or the disk of the server was not deleted in time.")), nil
		}
		return steps.Finish(nil), nil
	},
})

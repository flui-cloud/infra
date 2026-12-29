package fake

import (
	"context"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	version = "0.1.0"
	poll    = 50 * time.Millisecond
	patient = 30 * time.Second
	// Settle is how long the simulated provider may hide a new object.
	Settle = 400 * time.Millisecond
)

type none struct{}

func flow[P, S any](first string, all map[string]steps.Step[P, S]) protocol.Handler {
	return steps.Flow[P, S]{Version: version, Format: 1, First: first, Steps: all}.Handle
}

// one is an operation of a single step that needs nothing kept in between.
func one[P any](f func(ctx context.Context, c client, op *steps.Op[P, none]) (steps.Next, error)) protocol.Handler {
	return flow("do", map[string]steps.Step[P, none]{
		"do": func(ctx context.Context, op *steps.Op[P, none]) (steps.Next, error) {
			c, err := open(op.Connection)
			if err != nil {
				return steps.Next{}, err
			}
			return f(ctx, c, op)
		},
	})
}

// create makes an object of Flui's at most once.
func create[P, S any](ctx context.Context, c client, op *steps.Op[P, S], t contract.ResourceType, role string, o object) (*contract.Resource, *steps.Next, error) {
	r, _, wait, err := createAndRead(ctx, c, op, t, role, o)
	return r, wait, err
}

// createAndRead also hands back what the provider answered, when it was made now.
func createAndRead[P, S any](ctx context.Context, c client, op *steps.Op[P, S], t contract.ResourceType, role string, o object) (*contract.Resource, object, *steps.Next, error) {
	var made object
	kind := kinds[t]
	o.Labels = op.Labels(role, o.Labels)
	r, wait, err := op.Create(ctx, steps.Creation{
		Type: t, Role: role, Settle: Settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			all, err := c.list(ctx, kind)
			if err != nil {
				return nil, err
			}
			for _, found := range matching(all, contract.Labels{contract.LabelInstallation: op.Installation}) {
				if found.Labels[contract.LabelKey] == op.Key && found.Labels[contract.LabelRole] == role {
					return resource(t, found), nil
				}
			}
			for _, found := range all {
				if o.Name != "" && found.Name == o.Name && found.Labels[contract.LabelKey] != op.Key {
					return nil, protocol.Errorf(protocol.Conflict, "Something named %q already exists in this account.", o.Name)
				}
			}
			return nil, nil
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			var err error
			if made, err = c.create(ctx, kind, o); err != nil {
				return nil, err
			}
			return resource(t, made), nil
		},
	})
	return r, made, wait, err
}

func resource(t contract.ResourceType, o object) *contract.Resource {
	r := &contract.Resource{Ref: contract.Ref{ID: o.ID, Location: o.text("location")}, Type: t, Name: o.Name,
		Role: o.Labels[contract.LabelRole], Key: o.Labels[contract.LabelKey]}
	if o.CreatedAt != nil {
		r.CreatedAt = *o.CreatedAt
	}
	return r
}

type serverState struct {
	Volume int `json:"volume"`
}

var createServer = flow("server", map[string]steps.Step[contract.CreateServerParams, serverState]{
	"server": func(ctx context.Context, op *steps.Op[contract.CreateServerParams, serverState]) (steps.Next, error) {
		c, err := open(op.Connection)
		if err != nil {
			return steps.Next{}, err
		}
		p := op.Params
		if p.Name == "" || p.Machine == "" {
			return steps.Next{}, protocol.Invalid("name", "A server needs a name and a machine.")
		}
		props := map[string]any{"machine": p.Machine, "location": p.Location, "zone": p.Zone, "power": "on"}
		if len(p.Networks) > 0 {
			props["network"], props["privateIp"] = p.Networks[0].Ref.ID, "10.0.0.10"
		}
		if len(p.Firewalls) > 0 {
			props["firewall"] = p.Firewalls[0].ID
		}
		if _, wait, err := create(ctx, c, op, contract.TypeServer, "main", object{Name: p.Name, Labels: p.Labels, Props: props}); wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("running"), nil
	},
	"running": func(ctx context.Context, op *steps.Op[contract.CreateServerParams, serverState]) (steps.Next, error) {
		c, err := open(op.Connection)
		if err != nil {
			return steps.Next{}, err
		}
		o, err := c.get(ctx, servers, op.Resource(contract.TypeServer, "main").ID)
		if err != nil && !protocol.Is(err, protocol.NotFound) {
			return steps.Next{}, err
		}
		if o.Status != "active" {
			return steps.Wait(poll, patient, "Waiting for the server to start",
				protocol.Errorf(protocol.Unavailable, "The server did not start in time.")), nil
		}
		return steps.Go("volumes"), nil
	},
	"volumes": func(ctx context.Context, op *steps.Op[contract.CreateServerParams, serverState]) (steps.Next, error) {
		c, err := open(op.Connection)
		if err != nil {
			return steps.Next{}, err
		}
		server := op.Resource(contract.TypeServer, "main").ID
		if op.State.Volume < len(op.Params.Volumes) {
			v := op.Params.Volumes[op.State.Volume]
			_, wait, err := create(ctx, c, op, contract.TypeVolume, v.Role, object{Name: v.Name, Labels: v.Labels,
				Props: map[string]any{"sizeGb": v.SizeGb, "server": server, "location": op.Params.Location}})
			if wait != nil || err != nil {
				return steps.OrWait(wait), err
			}
			op.State.Volume++
			return steps.Go("volumes"), nil
		}
		o, err := c.get(ctx, servers, server)
		if err != nil {
			return steps.Next{}, err
		}
		s := toServer(o)
		for _, v := range op.Params.Volumes {
			r := op.Resource(contract.TypeVolume, v.Role)
			s.Volumes = append(s.Volumes, contract.AttachedVolume{Ref: r.Ref, Role: v.Role, Device: device(r.ID), SizeGb: v.SizeGb})
		}
		return steps.Finish(s), nil
	},
})

type networkState struct {
	Subnet int `json:"subnet"`
}

var createNetwork = flow("network", map[string]steps.Step[contract.CreateNetworkParams, networkState]{
	"network": func(ctx context.Context, op *steps.Op[contract.CreateNetworkParams, networkState]) (steps.Next, error) {
		c, err := open(op.Connection)
		if err != nil {
			return steps.Next{}, err
		}
		p := op.Params
		if _, wait, err := create(ctx, c, op, contract.TypeNetwork, "main", object{Name: p.Name, Labels: p.Labels,
			Props: map[string]any{"range": p.Range, "location": p.Location}}); wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("subnets"), nil
	},
	"subnets": func(ctx context.Context, op *steps.Op[contract.CreateNetworkParams, networkState]) (steps.Next, error) {
		c, err := open(op.Connection)
		if err != nil {
			return steps.Next{}, err
		}
		network := op.Resource(contract.TypeNetwork, "main").ID
		if op.State.Subnet < len(op.Params.Subnets) {
			s := op.Params.Subnets[op.State.Subnet]
			if _, wait, err := create(ctx, c, op, contract.TypeSubnet, "subnet-"+s.Location, object{
				Props: map[string]any{"range": s.Range, "location": s.Location, "network": network}}); wait != nil || err != nil {
				return steps.OrWait(wait), err
			}
			op.State.Subnet++
			return steps.Go("subnets"), nil
		}
		n, err := readNetwork(ctx, c, network)
		if protocol.Is(err, protocol.NotFound) {
			return steps.Wait(poll, patient, "Waiting for the network", nil), nil
		}
		return steps.Finish(n), err
	},
})

// issueKey hands out a secret the provider shows once. If the answer that
// carried it was lost, the key found again is useless: it goes, and a new one
// is made.
var issueKey = one(func(ctx context.Context, c client, op *steps.Op[contract.IssueKeyParams, none]) (steps.Next, error) {
	labels := op.Labels("main", nil)
	all, err := c.list(ctx, access)
	if err != nil {
		return steps.Next{}, err
	}
	for _, lost := range matching(all, labels) {
		if err := c.remove(ctx, access, lost.ID); err != nil && !protocol.Is(err, protocol.NotFound) {
			return steps.Next{}, err
		}
	}
	r, made, wait, err := createAndRead(ctx, c, op, contract.TypeAccessKey, "main", object{Props: map[string]any{"bucket": op.Params.Bucket}})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Finish(contract.IssuedKey{Ref: r.Ref, AccessKey: r.ID, SecretKey: made.text("secret")}), nil
})

type deleteState struct{}

// order is the one in which things can go: what uses another goes first.
var order = []contract.ResourceType{contract.TypeVolume, contract.TypeServer, contract.TypeFirewall,
	contract.TypeSubnet, contract.TypeNetwork, contract.TypeSSHKey, contract.TypeAccessKey}

// drain deletes the operation's resources one per call.
func drain[P, S any](ctx context.Context, op *steps.Op[P, S]) (steps.Next, error) {
	c, err := open(op.Connection)
	if err != nil {
		return steps.Next{}, err
	}
	for _, r := range op.Resources {
		if _, ok := kinds[r.Type]; !ok {
			return steps.Next{}, protocol.Invalid("resources", "This module does not know how to delete a %s.", r.Type)
		}
	}
	for _, t := range order {
		for i := range op.Resources {
			r := &op.Resources[i]
			if r.Type != t {
				continue
			}
			o, err := c.get(ctx, kinds[t], r.ID)
			if protocol.Is(err, protocol.NotFound) && op.Young(r, Settle) {
				return steps.Wait(poll, patient, "Waiting for the provider to show "+r.ID, nil), nil
			}
			if err == nil {
				if o.Labels[contract.LabelInstallation] != op.Installation {
					return steps.Next{}, protocol.Errorf(protocol.InvalidRequest, "%s does not belong to this installation of Flui.", r.ID)
				}
				err = c.remove(ctx, kinds[t], r.ID)
			}
			if err != nil && !protocol.Is(err, protocol.NotFound) {
				return steps.Next{}, err
			}
			op.Forget(t, r.ID)
			return steps.Go("do"), nil
		}
	}
	return steps.Finish(nil), nil
}

var deleteResources = flow("read", map[string]steps.Step[contract.DeleteResourcesParams, deleteState]{
	"read": func(_ context.Context, op *steps.Op[contract.DeleteResourcesParams, deleteState]) (steps.Next, error) {
		op.Resources = op.Params.Resources
		return steps.Go("do"), nil
	},
	"do": drain[contract.DeleteResourcesParams, deleteState],
})

// deleteOne removes a thing by its own id, and what hangs from it.
func deleteOne(t contract.ResourceType, child string, link string) protocol.Handler {
	return one(func(ctx context.Context, c client, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		if child != "" {
			all, err := c.list(ctx, child)
			if err != nil {
				return steps.Next{}, err
			}
			for _, o := range all {
				if o.text(link) != op.Params.Ref.ID {
					continue
				}
				if child == volumes {
					err = c.patch(ctx, child, o.ID, object{Props: map[string]any{link: ""}})
				} else {
					err = c.remove(ctx, child, o.ID)
				}
				if err != nil && !protocol.Is(err, protocol.NotFound) {
					return steps.Next{}, err
				}
			}
		}
		err := c.remove(ctx, kinds[t], op.Params.Ref.ID)
		if protocol.Is(err, protocol.NotFound) {
			err = nil
		}
		return steps.Finish(nil), err
	})
}

var power = one(func(ctx context.Context, c client, op *steps.Op[contract.PowerParams, none]) (steps.Next, error) {
	to := map[string]string{"on": "on", "off": "off", "reboot": "on"}[op.Params.To]
	if to == "" {
		return steps.Next{}, protocol.Invalid("to", "A server can be turned on, off or rebooted.")
	}
	id := op.Params.Ref.ID
	if err := c.patch(ctx, servers, id, object{Props: map[string]any{"power": to}}); err != nil {
		return steps.Next{}, err
	}
	o, err := c.get(ctx, servers, id)
	return steps.Finish(toServer(o)), err
})

func change[P, R any](kind string, ref func(P) contract.Ref, props func(P) map[string]any, read func(object) R) protocol.Handler {
	return one(func(ctx context.Context, c client, op *steps.Op[P, none]) (steps.Next, error) {
		id := ref(op.Params).ID
		if err := c.patch(ctx, kind, id, object{Props: props(op.Params)}); err != nil {
			return steps.Next{}, err
		}
		o, err := c.get(ctx, kind, id)
		return steps.Finish(read(o)), err
	})
}

package vultr

import (
	"context"
	"slices"
	"time"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// thing is anything Flui made, whatever it is.
type thing struct {
	contract.Resource
	labels contract.Labels
}

func thingOf(kind contract.ResourceType, id, region, name string, labels contract.Labels, made string) thing {
	return thing{contract.Resource{Ref: at(id, region), Type: kind, Name: name, Role: labels[contract.LabelRole],
		Key: labels[contract.LabelKey], CreatedAt: since(made)}, labels}
}

func serverThing(i govultr.Instance) thing {
	return thingOf(contract.TypeServer, i.ID, i.Region, i.Label, untagged(i.Tags), i.DateCreated)
}

func volumeThing(b govultr.BlockStorage) thing {
	name, labels := marked(b.Label)
	return thingOf(contract.TypeVolume, b.ID, b.Region, name, labels, b.DateCreated)
}

func firewallThing(g govultr.FirewallGroup) thing {
	name, labels := marked(g.Description)
	return thingOf(contract.TypeFirewall, g.ID, "", name, labels, g.DateCreated)
}

func networkThing(v govultr.VPC) thing {
	name, labels := marked(v.Description)
	return thingOf(contract.TypeNetwork, v.ID, v.Region, name, labels, v.DateCreated)
}

// kind is one sort of thing: how to find it and how to delete it. drop says
// whether Vultr took the request to delete it, or something had to go first.
type kind struct {
	is   contract.ResourceType
	list func(ctx context.Context, a account) ([]thing, error)
	get  func(ctx context.Context, a account, id string) (thing, error)
	drop func(ctx context.Context, a account, id string) (bool, error)
}

func each[T any](found []T, err error, convert func(T) thing) ([]thing, error) {
	out := []thing{}
	for _, one := range found {
		out = append(out, convert(one))
	}
	return out, err
}

func alone[T any](found *T, err error, convert func(T) thing) (thing, error) {
	if err != nil {
		return thing{}, err
	}
	return convert(*found), nil
}

// kinds are in the order in which things can go: what uses another goes first.
var kinds = []kind{serverKind, volumeKind, firewallKind, networkKind}

var serverKind = kind{contract.TypeServer,
	func(ctx context.Context, a account) ([]thing, error) {
		found, err := a.instances(ctx)
		return each(found, err, serverThing)
	},
	func(ctx context.Context, a account, id string) (thing, error) {
		found, err := a.instance(ctx, id)
		return alone(found, err, serverThing)
	},
	func(ctx context.Context, a account, id string) (bool, error) {
		return true, told(ctx, func(ctx context.Context) error { return a.Instance.Delete(ctx, id) })
	}}

var volumeKind = kind{contract.TypeVolume,
	func(ctx context.Context, a account) ([]thing, error) {
		found, err := a.blocks(ctx)
		return each(found, err, volumeThing)
	},
	func(ctx context.Context, a account, id string) (thing, error) {
		found, err := a.block(ctx, id)
		return alone(found, err, volumeThing)
	},
	func(ctx context.Context, a account, id string) (bool, error) {
		b, err := a.block(ctx, id)
		if err != nil {
			return false, err
		}
		if b.AttachedToInstance != "" {
			return false, a.release(ctx, id)
		}
		return true, told(ctx, func(ctx context.Context) error { return a.BlockStorage.Delete(ctx, id) })
	}}

// Vultr deletes a firewall in use and leaves its servers open to everybody.
var firewallKind = kind{contract.TypeFirewall,
	func(ctx context.Context, a account) ([]thing, error) {
		found, err := every(ctx, a.FirewallGroup.List)
		return each(found, err, firewallThing)
	},
	func(ctx context.Context, a account, id string) (thing, error) {
		found, err := a.group(ctx, id)
		return alone(found, err, firewallThing)
	},
	func(ctx context.Context, a account, id string) (bool, error) {
		behind, err := a.behind(ctx, id)
		if err != nil || len(behind) > 0 {
			return false, err
		}
		return true, told(ctx, func(ctx context.Context) error { return a.FirewallGroup.Delete(ctx, id) })
	}}

// Vultr deletes a network in use and cuts its servers off from each other.
var networkKind = kind{contract.TypeNetwork,
	func(ctx context.Context, a account) ([]thing, error) {
		found, err := every(ctx, a.VPC.List)
		return each(found, err, networkThing)
	},
	func(ctx context.Context, a account, id string) (thing, error) {
		found, err := a.vpc(ctx, id)
		return alone(found, err, networkThing)
	},
	func(ctx context.Context, a account, id string) (bool, error) {
		joined, err := a.joined(ctx, id)
		if err != nil || joined > 0 {
			return false, err
		}
		return true, told(ctx, func(ctx context.Context) error { return a.VPC.Delete(ctx, id) })
	}}

func taken(name string) error {
	return protocol.Errorf(protocol.Conflict, "Something named %q is already there at Vultr.", name)
}

// mine finds what this operation made in a role. Something else of the same
// name is in the way: Vultr would take both, and nobody could tell them apart.
func mine[P, S any](ctx context.Context, a account, op *steps.Op[P, S], k kind, role, name string) (*contract.Resource, error) {
	all, err := k.list(ctx, a)
	if err != nil {
		return nil, err
	}
	want := contract.Labels{contract.LabelInstallation: op.Installation, contract.LabelKey: op.Key, contract.LabelRole: role}
	named := false
	for _, t := range all {
		if module.Has(t.labels, want) {
			return &t.Resource, nil
		}
		named = named || t.Name == name
	}
	if named {
		return nil, taken(name)
	}
	return nil, nil
}

// makeOnce makes one thing at most once. Vultr has no token against repeated
// calls, so after a lost answer the thing is looked for.
func makeOnce[P, S any](ctx context.Context, a account, op *steps.Op[P, S], k kind, role, name string,
	create func(ctx context.Context) (id, region string, err error)) (*contract.Resource, *steps.Next, error) {
	return op.Create(ctx, steps.Creation{Type: k.is, Role: role, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) { return mine(ctx, a, op, k, role, name) },
		Create: func(ctx context.Context) (*contract.Resource, error) {
			id, region, err := create(ctx)
			if err != nil {
				return nil, err
			}
			if id == "" {
				return nil, unreadable()
			}
			return &contract.Resource{Ref: at(id, region), Name: name}, nil
		}})
}

func findResources(ctx context.Context, c *protocol.Connection, p contract.FindParams) (contract.FindResult, error) {
	out := contract.FindResult{Resources: []contract.Resource{}}
	if p.Installation == "" {
		return out, protocol.Invalid("installation", "Say which installation of Flui to look for.")
	}
	want := contract.Labels{contract.LabelInstallation: p.Installation}
	if p.Key != "" {
		want[contract.LabelKey] = p.Key
	}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	for _, k := range kinds {
		all, err := k.list(ctx, a)
		if err != nil {
			return out, err
		}
		for _, t := range all {
			if module.Has(t.labels, want) {
				out.Resources = append(out.Resources, t.Resource)
			}
		}
	}
	return out, nil
}

// deleteState remembers what was already asked to go: from then on, not
// finding it means it is gone, however recent it is.
type deleteState struct {
	Asked map[string]bool `json:"asked,omitempty"`
}

func (s *deleteState) ask(id string) {
	if s.Asked == nil {
		s.Asked = map[string]bool{}
	}
	s.Asked[id] = true
}

// kindOf is one the first step already knows.
func kindOf(t contract.ResourceType) kind {
	return kinds[slices.IndexFunc(kinds, func(k kind) bool { return k.is == t })]
}

func leavingOrder() []contract.ResourceType {
	out := []contract.ResourceType{}
	for _, k := range kinds {
		out = append(out, k.is)
	}
	return out
}

type deletion = steps.Op[contract.DeleteResourcesParams, deleteState]

var deleteResources = flow("read", map[string]action[contract.DeleteResourcesParams, deleteState]{
	"read": func(_ context.Context, _ account, op *deletion) (steps.Next, error) {
		for _, r := range op.Params.Resources {
			if !slices.ContainsFunc(kinds, func(k kind) bool { return k.is == r.Type }) {
				return steps.Next{}, protocol.Invalid("resources", "This module does not know how to delete a %s.", r.Type)
			}
		}
		op.Resources = op.Params.Resources
		return steps.Go("do"), nil
	},
	"do": func(ctx context.Context, a account, op *deletion) (steps.Next, error) {
		return steps.Drain(op, "do", leavingOrder(), func(r *contract.Resource) (steps.Next, error) { return remove(ctx, a, op, kindOf(r.Type), r) })
	},
})

const (
	goingAway = "Deleting what was made"
	slowToGo  = "Vultr did not delete everything in time. Something may still use it."
)

// remove deletes one thing and goes on once Vultr no longer shows it.
func remove(ctx context.Context, a account, op *deletion, k kind, r *contract.Resource) (steps.Next, error) {
	there, err := k.get(ctx, a, r.ID)
	if protocol.Is(err, protocol.NotFound) {
		if op.Young(r, settle) && !op.State.Asked[r.ID] {
			return waiting("Waiting for Vultr to show what to delete", slowToGo), nil
		}
		op.Forget(r.Type, r.ID)
		return steps.Go("do"), nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	if there.labels[contract.LabelInstallation] != op.Installation {
		return steps.Next{}, protocol.Errorf(protocol.InvalidRequest, "%s does not belong to this installation of Flui.", r.ID)
	}
	return dropping(ctx, a, &op.State, k, r.ID, goingAway, slowToGo)
}

// dropping asks once for something to go, and then waits. What Vultr refuses
// for now is asked again for a while, and the refusal is told at the end.
func dropping(ctx context.Context, a account, st *deleteState, k kind, id, progress, overdue string) (steps.Next, error) {
	if st.Asked[id] {
		return waiting(progress, overdue), nil
	}
	done, err := k.drop(ctx, a, id)
	if protocol.Is(err, protocol.NotFound) {
		done, err = true, nil
	}
	if next, stuck := stubborn(err, progress); stuck {
		return next, nil
	}
	if err != nil {
		return steps.Next{}, err
	}
	if done {
		st.ask(id)
	}
	return waiting(progress, overdue), nil
}

const stubbornFor = 5 * time.Minute

// stubborn is a refusal that may pass on its own.
func stubborn(err error, progress string) (steps.Next, bool) {
	for _, code := range []protocol.Code{protocol.Conflict, protocol.InvalidRequest} {
		if protocol.Is(err, code) {
			return steps.Wait(pace, stubbornFor, progress, err.(*protocol.Error)), true
		}
	}
	return steps.Next{}, false
}

// deleting is the deletion of one thing asked for by itself. ready refuses
// it when something still needs the thing.
func deleting(k kind, what string, ready func(ctx context.Context, a account, t thing) error) protocol.Handler {
	return flow("do", map[string]action[contract.RefParams, deleteState]{
		"do": func(ctx context.Context, a account, op *steps.Op[contract.RefParams, deleteState]) (steps.Next, error) {
			_, id := module.Split(op.Params.Ref)
			there, err := k.get(ctx, a, id)
			if protocol.Is(err, protocol.NotFound) {
				return steps.Finish(nil), nil
			}
			if err != nil {
				return steps.Next{}, err
			}
			if ready != nil && !op.State.Asked[id] {
				if err := ready(ctx, a, there); err != nil {
					return steps.Next{}, err
				}
			}
			return dropping(ctx, a, &op.State, k, id, "Deleting the "+what, "The "+what+" was not deleted in time.")
		},
	})
}

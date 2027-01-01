package openstack

import (
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/steps"
)

// Servers and volumes keep labels. Everything of the network service keeps one
// line of text, and the labels go there. Where a cloud keeps no such line for a
// thing, they go in its name.
const (
	longest  = 255
	mainRole = "main"
	rootRole = "root"

	// What belongs to a network or to a server says which one, so that it is
	// found when that is already gone.
	labelNetwork = "flui-network"
	labelServer  = "flui-server"
)

func mine[P, S any](op *steps.Op[P, S], role string) contract.Labels {
	return contract.Labels{contract.LabelInstallation: op.Installation, contract.LabelKey: op.Key, contract.LabelRole: role}
}

// text writes the labels beside a name, or in it.
func text(describes bool, name string, l contract.Labels) (cloud.Text, error) {
	line, err := module.Marked(name, l, longest)
	if err != nil || !describes {
		return cloud.Text{Name: line}, err
	}
	return cloud.Text{Name: name, Description: line}, nil
}

// said reads them back, wherever they are.
func said(name, description string, tags []string) (string, contract.Labels) {
	if _, l := module.Unmarked(description); len(l) > 0 {
		return name, l
	}
	if plain, l := module.Unmarked(name); len(l) > 0 {
		return plain, l
	}
	return name, fromTags(tags)
}

func toTags(l contract.Labels) []string {
	out := make([]string, 0, len(l))
	for k, v := range l {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

func fromTags(list []string) contract.Labels {
	out := contract.Labels{}
	for _, t := range list {
		if k, v, ok := strings.Cut(t, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}

// pick finds what an earlier attempt made. The name on something else means
// that it is taken.
func pick[T any](all []T, want contract.Labels, name, region string, read kept[T]) (*contract.Resource, error) {
	busy := false
	for _, one := range all {
		has, r := read(one, region)
		if module.Has(has, want) {
			return r, nil
		}
		busy = busy || name != "" && r.Name == name
	}
	if busy {
		return nil, taken(name)
	}
	return nil, nil
}

func labels(m map[string]string) contract.Labels {
	if m == nil {
		return contract.Labels{}
	}
	return m
}

// resource is what the labels of a thing say about it.
func resource(t contract.ResourceType, region, id, name string, l contract.Labels) *contract.Resource {
	return &contract.Resource{Ref: contract.Ref{ID: id, Location: region}, Type: t, Name: name, Role: l[contract.LabelRole], Key: l[contract.LabelKey]}
}

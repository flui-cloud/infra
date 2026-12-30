package steps

import (
	"slices"

	"github.com/flui-cloud/infra/contract"
)

// atOnce keeps one call within its time, and the provider from refusing for
// too many requests.
const atOnce = 10

// Drain deletes what the operation lists, one type after the other: what uses
// another goes first. All of one type are asked to go in the same call, since
// a provider can take minutes for each. remove asks for one, and forgets it
// once the provider no longer shows it. The step that calls Drain is named
// step.
func Drain[P, S any](op *Op[P, S], step string, order []contract.ResourceType, remove func(r *contract.Resource) (Next, error)) (Next, error) {
	for _, t := range order {
		left := slices.DeleteFunc(slices.Clone(op.Resources), func(r contract.Resource) bool { return r.Type != t })
		if len(left) == 0 {
			continue
		}
		var wait Next
		for i := range left[:min(len(left), atOnce)] {
			next, err := remove(&left[i])
			if err != nil {
				return Next{}, err
			}
			if next.wait > 0 && (wait.wait == 0 || next.limit < wait.limit) {
				wait = next
			}
		}
		if op.count(t) < len(left) {
			return Go(step), nil
		}
		return wait, nil
	}
	return Finish(nil), nil
}

func (o *Op[P, S]) count(t contract.ResourceType) int {
	n := 0
	for _, r := range o.Resources {
		if r.Type == t {
			n++
		}
	}
	return n
}

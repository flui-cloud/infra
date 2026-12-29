package module

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// Everywhere asks several regions at once. One that does not answer fails the
// whole: a missing answer must not read as "nothing there".
func Everywhere[T any](ctx context.Context, regions []string, f func(ctx context.Context, region string) (T, error)) ([]T, error) {
	out, failed := make([]T, len(regions)), make([]error, len(regions))
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var all sync.WaitGroup
	for i, r := range regions {
		all.Go(func() {
			if out[i], failed[i] = f(ctx, r); failed[i] != nil {
				stop()
			}
		})
	}
	all.Wait()
	var first error
	for _, err := range failed {
		if err != nil && (first == nil || errors.Is(first, context.Canceled)) {
			first = err
		}
	}
	return out, first
}

// Split reads an id as Flui saved it before modules: "GRA11/id".
func Split(ref contract.Ref) (region, id string) {
	if before, after, found := strings.Cut(ref.ID, "/"); found {
		return before, after
	}
	return ref.Location, ref.ID
}

// Search are the regions to look in for something: the one it was made in, or
// all of them when that is not known exactly.
func Search(known []string, region string) []string {
	for _, r := range known {
		if r == region {
			return []string{r}
		}
	}
	return known
}

// Locate finds something by its id and says in which region it is. With no
// region and no error, it is nowhere.
func Locate[T any](ctx context.Context, regions []string, get func(ctx context.Context, region string) (T, error)) (T, string, error) {
	type hit struct {
		value T
		found bool
	}
	var none T
	hits, err := Everywhere(ctx, regions, func(ctx context.Context, region string) (hit, error) {
		v, err := get(ctx, region)
		if protocol.Is(err, protocol.NotFound) {
			return hit{}, nil
		}
		return hit{v, true}, err
	})
	if err != nil {
		return none, "", err
	}
	for i, h := range hits {
		if h.found {
			return h.value, regions[i], nil
		}
	}
	return none, "", nil
}

// Gone treats something already deleted as deleted.
func Gone(err error) error {
	if protocol.Is(err, protocol.NotFound) {
		return nil
	}
	return err
}

// Has says whether every wanted label is there with its value.
func Has(have map[string]string, want contract.Labels) bool {
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

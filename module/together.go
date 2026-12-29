package module

import (
	"context"
	"sync"
)

// Together runs a few reads at once, and stops them all when one fails.
func Together(ctx context.Context, all ...func(ctx context.Context) error) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var first error
	var once sync.Once
	var running sync.WaitGroup
	for _, f := range all {
		running.Go(func() {
			if err := f(ctx); err != nil {
				once.Do(func() { first = err; stop() })
			}
		})
	}
	running.Wait()
	return first
}

// Into is a read that keeps what a list answers.
func Into[T any](to *[]T, list func(ctx context.Context) ([]T, error)) func(ctx context.Context) error {
	return func(ctx context.Context) (err error) {
		*to, err = list(ctx)
		return err
	}
}

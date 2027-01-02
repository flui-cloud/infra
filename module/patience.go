package module

import (
	"context"
	"errors"
	"time"

	"github.com/flui-cloud/infra/protocol"
)

const (
	breath = 200 * time.Millisecond
	// enough is longer than the half minute some providers stay closed after
	// too many calls.
	enough = 40 * time.Second
)

// Patiently makes a call again while the provider says only that it came too
// soon. That is a refusal, so nothing was done, not even by a change. It gives
// up early when the time of the request would end first.
func Patiently[T any](ctx context.Context, call func() (T, error)) (T, error) {
	began := time.Now()
	for n := 1; ; n++ {
		out, err := call()
		var e *protocol.Error
		if !errors.As(err, &e) || e.Code != protocol.RateLimited {
			return out, err
		}
		wait := max(time.Duration(min(n, 10))*breath, time.Duration(e.RetryAfterMs)*time.Millisecond)
		if end, set := ctx.Deadline(); time.Since(began)+wait > enough || set && time.Until(end) < wait {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, err
		case <-time.After(wait):
		}
	}
}

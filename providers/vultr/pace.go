package vultr

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/flui-cloud/infra/rest"
)

// Vultr answers 30 calls a second from one address, and refuses the rest.
const (
	spacing  = 40 * time.Millisecond
	again    = 2
	patience = 3 * time.Second
)

// paced sends the calls of every request one after the other at a rate Vultr
// accepts. Another program can use up the rate too, so a read that was refused
// is sent again. A change never is: that is decided by who asked for it.
type paced struct {
	next http.RoundTripper
	mu   sync.Mutex
	turn time.Time
}

func (p *paced) RoundTrip(r *http.Request) (*http.Response, error) {
	for tried := 0; ; tried++ {
		if err := pause(r.Context(), p.wait()); err != nil {
			return nil, err
		}
		res, err := p.next.RoundTrip(r)
		if err != nil || res.StatusCode != http.StatusTooManyRequests || r.Method != http.MethodGet || tried == again {
			return res, err
		}
		hold := max(rest.Wait(res.Header), time.Second)
		if hold > patience {
			return res, nil
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxHeard))
		_ = res.Body.Close()
		if err := pause(r.Context(), hold); err != nil {
			return nil, err
		}
	}
}

// wait takes the next turn, and says how far away it is.
func (p *paced) wait() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	turn := p.turn
	if turn.Before(now) {
		turn = now
	}
	p.turn = turn.Add(spacing)
	return turn.Sub(now)
}

func pause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

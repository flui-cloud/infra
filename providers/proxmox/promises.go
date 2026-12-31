package proxmox

import (
	"context"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
)

// unclaimed is how long an address waits for a server that never shows it.
const unclaimed = 2 * time.Minute

type promise struct {
	mark string
	made time.Time
}

// promises are the addresses chosen for servers that do not show them yet.
// Servers made together would all see the same one free. The turn is held from
// the reading of the servers to the choice, so that no choice is made on what
// was read before the last one.
type promises struct {
	turn chan struct{}
	held map[string]promise
}

var promised = &promises{turn: make(chan struct{}, 1), held: map[string]promise{}}

// choose gives the server with a mark an address nobody has or is about to get.
func (p *promises) choose(ctx context.Context, a account, mark string) (*contract.AssignedAddress, error) {
	select {
	case p.turn <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-p.turn }()
	all, err := a.ours(ctx)
	if err != nil {
		return nil, err
	}
	p.settle(a, all)
	free, err := a.pool.free(all, func(ip string) bool {
		one, held := p.held[a.base+" "+ip]
		return held && one.mark != mark
	})
	if err != nil {
		return nil, err
	}
	p.held[a.base+" "+free.IP] = promise{mark: mark, made: time.Now()}
	return free, nil
}

// settle forgets the promises that were kept, and those nobody came for.
func (p *promises) settle(a account, all []server) {
	for _, s := range all {
		_, with := parts(s.config["ipconfig0"])
		ip, _, _ := strings.Cut(with["ip"], "/")
		if key := a.base + " " + ip; p.held[key].mark == s.ID {
			delete(p.held, key)
		}
	}
	for key, one := range p.held {
		if time.Since(one.made) > unclaimed {
			delete(p.held, key)
		}
	}
}

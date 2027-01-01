// Package openstack is the module for any OpenStack cloud, public or run by a
// company. It asks the cloud what it can do instead of knowing it.
package openstack

import (
	"context"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const version = "0.1.0"

// The tests build the module with shorter ones.
var (
	paceText   = "3s"
	settleText = "20s"
	calmText   = "5s"

	pace   = duration(paceText)
	settle = duration(settleText)
	// calm is how long the cloud keeps showing the status from before a change.
	calm = duration(calmText)
)

const patient = 10 * time.Minute

func duration(text string) time.Duration {
	d, err := time.ParseDuration(text)
	if err != nil {
		panic(err)
	}
	return d
}

// account is a project of a cloud, and what the person chose about it.
type account struct {
	*cloud.Session
	// publicNetwork is a name or an id, and addresses is floating or direct.
	publicNetwork, addresses string
	// signIn is where the person signs in, as the credential file says.
	signIn string
}

func open(ctx context.Context, c *protocol.Connection) (*account, error) {
	if c == nil {
		c = &protocol.Connection{}
	}
	a := &account{publicNetwork: strings.TrimSpace(c.Settings["publicNetwork"]), addresses: strings.ToLower(strings.TrimSpace(c.Settings["publicAddresses"]))}
	if a.addresses != "" && a.addresses != floating && a.addresses != direct {
		return nil, protocol.Invalid("publicAddresses", "Write %s or %s, or leave it empty.", floating, direct)
	}
	l, err := read(c.Secrets["credentials"], c.Secrets["password"])
	if err != nil {
		return nil, err
	}
	if l.Web, err = webFor(strings.TrimSpace(c.Settings["certificate"])); err != nil {
		return nil, err
	}
	a.signIn = l.AuthURL
	a.Session, err = cloud.Open(ctx, l)
	return a, err
}

func missing(what string) error {
	return protocol.Errorf(protocol.NotFound, "There is no %s with that id in this cloud.", what)
}

func taken(name string) error {
	return protocol.Errorf(protocol.Conflict, "Something named %q already exists in this project of the cloud.", name)
}

func tooSlow(what string) *protocol.Error { return protocol.Errorf(protocol.Unavailable, "%s", what) }

type action[P, S any] func(ctx context.Context, a *account, op *steps.Op[P, S]) (steps.Next, error)

func flow[P, S any](first string, all map[string]action[P, S]) protocol.Handler {
	named := make(map[string]steps.Step[P, S], len(all))
	for name, do := range all {
		named[name] = func(ctx context.Context, op *steps.Op[P, S]) (steps.Next, error) {
			a, err := open(ctx, op.Connection)
			if err != nil {
				return steps.Next{}, err
			}
			return do(ctx, a, op)
		}
	}
	return steps.Flow[P, S]{Version: version, Format: 1, First: first, Steps: named}.Handle
}

type none struct{}

func now() int64 { return time.Now().UnixMilli() }

// shown waits for the cloud to show something just made, where err says that
// it is not there.
func shown[P, S any](op *steps.Op[P, S], r *contract.Resource, err error) (steps.Next, error) {
	if protocol.Is(err, protocol.NotFound) && r != nil && op.Young(r, settle) {
		return steps.Wait(pace, patient, "Waiting for the cloud to show what was made", nil), nil
	}
	return steps.Next{}, err
}

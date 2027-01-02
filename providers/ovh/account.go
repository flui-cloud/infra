// Package ovh is the OVHcloud module. OVHcloud's public cloud is OpenStack;
// what differs from it, or from what Flui expects, is handled here.
package ovh

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
	"github.com/flui-cloud/infra/steps"
)

const (
	version    = "0.4.0"
	defaultURL = "https://auth.cloud.ovh.net/v3"
	domain     = "Default"
)

// The tests build the module with shorter ones.
var (
	paceText   = "3s"
	settleText = "20s"
	bootText   = "120s"
	crashText  = "30s"
	calmText   = "5s"

	pace   = duration(paceText)
	settle = duration(settleText)
	// bootWait is how long the console is watched for the system starting.
	bootWait = duration(bootText)
	// crashWait is how long it is watched for the private interface failing.
	crashWait = duration(crashText)
	// calm is how long the provider keeps showing the status from before a restart.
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

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// connected says whether there is an account to use at all.
func connected(c *protocol.Connection) bool {
	return c != nil && (c.Settings["username"] != "" || c.Secrets["password"] != "")
}

func open(ctx context.Context, c *protocol.Connection) (*openstack.Session, error) {
	if c == nil || c.Settings["username"] == "" {
		return nil, protocol.Invalid("username", "The OpenStack username is missing.")
	}
	if c.Secrets["password"] == "" {
		return nil, protocol.Invalid("password", "The OpenStack password is missing.")
	}
	address := setting(c, "authUrl", defaultURL)
	if !rest.Private(address) {
		return nil, protocol.Invalid("authUrl", "The sign-in address must start with https.")
	}
	return openstack.Open(ctx, openstack.Login{AuthURL: strings.TrimRight(address, "/"), Username: c.Settings["username"],
		Password: c.Secrets["password"], UserDomain: setting(c, "userDomain", domain)})
}

func setting(c *protocol.Connection, key, otherwise string) string {
	if c != nil && c.Settings[key] != "" {
		return c.Settings[key]
	}
	return otherwise
}

func missing(what string) error {
	return protocol.Errorf(protocol.NotFound, "There is no %s with that id at OVHcloud.", what)
}

// Networks and subnets get their labels in a second call, which can be lost.
// Their name says whose they are from the start.
var marked = regexp.MustCompile(`^(.*)-f([0-9a-f]{8})([0-9a-f]{12})$`)

func hash(text string, n int) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:n]
}

func mark(name, installation, key string) string {
	return name + "-f" + hash(installation, 8) + hash(installation+"\n"+key, 12)
}

// plain is the name a person chose.
func plain(name string) string {
	if m := marked.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return name
}

// owned says whether a marked name belongs to this installation and, when a
// key is given, to that key.
func owned(name, installation, key string) bool {
	m := marked.FindStringSubmatch(name)
	return m != nil && m[2] == hash(installation, 8) && (key == "" || m[3] == hash(installation+"\n"+key, 12))
}

func flow[P, S any](first string, all map[string]action[P, S]) protocol.Handler {
	named := make(map[string]steps.Step[P, S], len(all))
	for name, do := range all {
		named[name] = func(ctx context.Context, op *steps.Op[P, S]) (steps.Next, error) {
			s, err := open(ctx, op.Connection)
			if err != nil {
				return steps.Next{}, err
			}
			return do(ctx, s, op)
		}
	}
	return steps.Flow[P, S]{Version: version, Format: 1, First: first, Steps: named}.Handle
}

type action[P, S any] func(ctx context.Context, s *openstack.Session, op *steps.Op[P, S]) (steps.Next, error)

func labels(m map[string]string) contract.Labels {
	if m == nil {
		return contract.Labels{}
	}
	return m
}

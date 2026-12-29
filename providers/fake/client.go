// Package fake is the module of the simulated provider. It offers every method
// of the contract, so Flui and the conformance tests can try all of them.
package fake

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

const (
	servers   = "servers"
	volumes   = "volumes"
	networks  = "networks"
	subnets   = "subnets"
	firewalls = "firewalls"
	keys      = "keys"
	records   = "records"
	access    = "access"
)

var kinds = map[contract.ResourceType]string{
	contract.TypeServer: servers, contract.TypeVolume: volumes, contract.TypeNetwork: networks,
	contract.TypeSubnet: subnets, contract.TypeFirewall: firewalls, contract.TypeSSHKey: keys,
	contract.TypeAccessKey: access,
}

type object struct {
	ID        string            `json:"id,omitempty"`
	Name      string            `json:"name,omitempty"`
	Status    string            `json:"status,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
	Props     map[string]any    `json:"props,omitempty"`
	CreatedAt *time.Time        `json:"createdAt,omitempty"`
}

func (o object) text(key string) string { s, _ := o.Props[key].(string); return s }
func (o object) number(key string) int  { n, _ := o.Props[key].(float64); return int(n) }

type client struct{ base, token string }

func open(c *protocol.Connection) (client, error) {
	if c == nil || c.Settings["endpoint"] == "" {
		return client{}, protocol.Invalid("endpoint", "The address of the provider is missing.")
	}
	return client{base: strings.TrimRight(c.Settings["endpoint"], "/"), token: c.Secrets["token"]}, nil
}

func (c client) call(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/v1/"+path, reader)
	if err != nil {
		return protocol.Invalid("endpoint", "The address of the provider is not valid.")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return protocol.Errorf(protocol.Unavailable, "The provider could not be reached.").From("", err.Error())
	}
	defer res.Body.Close()
	if res.StatusCode < 300 {
		if out == nil {
			return nil
		}
		return json.NewDecoder(res.Body).Decode(out)
	}
	var said protocol.ProviderError
	_ = json.NewDecoder(res.Body).Decode(&said)
	var failure *protocol.Error
	switch {
	case res.StatusCode == 401:
		failure = protocol.Errorf(protocol.InvalidCredentials, "The provider refused the token.")
	case res.StatusCode == 404:
		failure = protocol.Errorf(protocol.NotFound, "There is nothing with that id.")
	case said.Code == "no_room":
		failure = protocol.Errorf(protocol.Capacity, "There is no room for that machine right now.")
	case res.StatusCode == 409:
		failure = protocol.Errorf(protocol.Conflict, "Something still uses it.")
		failure.Retryable = true
	default:
		failure = protocol.Errorf(protocol.Unavailable, "The provider had a problem.")
	}
	return failure.From(said.Code, said.Message)
}

func (c client) list(ctx context.Context, kind string) ([]object, error) {
	var out []object
	return out, c.call(ctx, http.MethodGet, kind, nil, &out)
}

func (c client) get(ctx context.Context, kind, id string) (object, error) {
	var out object
	return out, c.call(ctx, http.MethodGet, kind+"/"+id, nil, &out)
}

func (c client) create(ctx context.Context, kind string, o object) (object, error) {
	var out object
	return out, c.call(ctx, http.MethodPost, kind, o, &out)
}

func (c client) patch(ctx context.Context, kind, id string, o object) error {
	return c.call(ctx, http.MethodPatch, kind+"/"+id, o, nil)
}

func (c client) remove(ctx context.Context, kind, id string) error {
	return c.call(ctx, http.MethodDelete, kind+"/"+id, nil, nil)
}

func matching(all []object, labels contract.Labels) []object {
	return slices.DeleteFunc(all, func(o object) bool {
		for k, v := range labels {
			if o.Labels[k] != v {
				return true
			}
		}
		return false
	})
}

func convert[T any](all []object, f func(object) T) []T {
	out := make([]T, 0, len(all))
	for _, o := range all {
		out = append(out, f(o))
	}
	return out
}

package openstack

import (
	"context"
	"encoding/json"
	"time"

	"github.com/flui-cloud/infra/protocol"
	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/availabilityzones"
	storagelimits "github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/limits"
	"github.com/gophercloud/gophercloud/v2/openstack/common/extensions"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/applicationcredentials"
)

// StorageLimits are how many volumes the project may have, and how big.
type StorageLimits = storagelimits.Absolute

// Quota is how much of something the project may have. Used is missing where
// the cloud only tells the limit, and a limit below zero is none.
type Quota struct {
	Limit int
	Used  *int
}

// Left is how many more can be made. Without an answer, nobody knows.
func (q Quota) Left() (int, bool) {
	if q.Limit < 0 || q.Used == nil && q.Limit > 0 {
		return 0, false
	}
	if q.Used == nil {
		return 0, true
	}
	return max(q.Limit-*q.Used, 0), true
}

// NetworkQuotas are the limits of the network service, by the name it gives to
// each thing. One that is not there is not known.
func (s *Session) NetworkQuotas(ctx context.Context, region string) (map[string]Quota, error) {
	full, err := quotas[struct {
		Limit *int `json:"limit"`
		Used  *int `json:"used"`
	}](ctx, s, region, "/details.json")
	if err == nil {
		out := map[string]Quota{}
		for name, q := range full {
			if q.Limit != nil {
				out[name] = Quota{Limit: *q.Limit, Used: q.Used}
			}
		}
		return out, nil
	}
	if !withheld(err) {
		return nil, err
	}
	limits, err := quotas[int](ctx, s, region, "")
	if withheld(err) {
		return map[string]Quota{}, nil
	}
	out := map[string]Quota{}
	for name, n := range limits {
		out[name] = Quota{Limit: n}
	}
	return out, err
}

// withheld is a cloud that does not tell, which stops nothing. A refusal to
// show the quotas has their name in it, and reads like one that is used up.
func withheld(err error) bool {
	return protocol.Is(err, protocol.NotFound) || protocol.Is(err, protocol.PermissionDenied) || protocol.Is(err, protocol.Quota)
}

// quotas leaves out what is not written as expected: a cloud can have limits of
// its own beside the usual ones.
func quotas[T any](ctx context.Context, s *Session, region, more string) (map[string]T, error) {
	return ask(ctx, s, Network, region, func(c *gophercloud.ServiceClient) (map[string]T, error) {
		var said struct {
			Quota map[string]json.RawMessage `json:"quota"`
		}
		res, err := c.Get(ctx, c.ServiceURL("quotas", part(s.ProjectID()))+more, &said, nil)
		if _, _, err := gophercloud.ParseResponse(res, err); err != nil {
			return nil, err
		}
		out := map[string]T{}
		for name, raw := range said.Quota {
			var one T
			if json.Unmarshal(raw, &one) == nil {
				out[name] = one
			}
		}
		return out, nil
	})
}

// Extensions are the parts the network service has here beside the basic ones.
func (s *Session) Extensions(ctx context.Context, region string) (map[string]bool, error) {
	return ask(ctx, s, Network, region, func(c *gophercloud.ServiceClient) (map[string]bool, error) {
		page, err := extensions.List(c).AllPages(ctx)
		if err != nil {
			return nil, err
		}
		all, err := extensions.ExtractExtensions(page)
		out := map[string]bool{}
		for _, one := range all {
			out[one.Alias] = true
		}
		return out, err
	})
}

func (s *Session) StorageLimits(ctx context.Context, region string) (StorageLimits, error) {
	return ask(ctx, s, BlockStorage, region, func(c *gophercloud.ServiceClient) (StorageLimits, error) {
		out, err := storagelimits.Get(ctx, c).Extract()
		if err != nil {
			return StorageLimits{}, err
		}
		return out.Absolute, nil
	})
}

// StorageZones are the zones a volume can be in.
func (s *Session) StorageZones(ctx context.Context, region string) ([]string, error) {
	return ask(ctx, s, BlockStorage, region, func(c *gophercloud.ServiceClient) ([]string, error) {
		page, err := availabilityzones.List(c).AllPages(ctx)
		if err != nil {
			return nil, err
		}
		all, err := availabilityzones.ExtractAvailabilityZones(page)
		out := []string{}
		for _, z := range all {
			if z.ZoneState.Available {
				out = append(out, z.ZoneName)
			}
		}
		return out, err
	})
}

// Ends is the last day of the application credential this session signed in
// with, or nothing when it has none or the cloud does not tell.
func (s *Session) Ends(ctx context.Context) (*time.Time, error) {
	if s.login.AppCredentialID == "" {
		return nil, nil
	}
	c := identity(s.cloud, s.login.AuthURL)
	found, err := applicationcredentials.Get(ctx, c, part(s.UserID()), part(s.login.AppCredentialID)).Extract()
	if err = refused(ctx, err); err != nil {
		if withheld(err) {
			return nil, nil
		}
		return nil, err
	}
	return When(found.ExpiresAt), nil
}

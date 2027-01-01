// Package openstack speaks to an OpenStack cloud: one login that spans every
// region, and the few compute, network, volume and image calls Flui needs.
package openstack

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/tokens"
	"github.com/gophercloud/gophercloud/v2/pagination"
)

const (
	maxPages     = 100
	Compute      = "compute"
	Network      = "network"
	BlockStorage = "volumev3"
	ImageService = "image"
)

// otherNames are the ones a service can have in the catalogue instead. Newer
// clouds only have the first.
var otherNames = map[string][]string{BlockStorage: {"block-storage", "block-store", "volume", "volumev2"}}

// ends are the addresses of a service, by region.
func (s *Session) ends(kind string) []tokens.Endpoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.named(kind)
	for _, other := range otherNames[kind] {
		if len(out) == 0 {
			out = s.third(s.named(other))
		}
	}
	return out
}

var versioned = regexp.MustCompile(`/v(\d+)(\.\d+)?(/|$)`)

// third keeps the addresses that speak version 3 of block storage.
func (s *Session) third(all []tokens.Endpoint) []tokens.Endpoint {
	out := []tokens.Endpoint{}
	for _, e := range all {
		switch v := versioned.FindStringSubmatch(e.URL); {
		case v == nil:
			e.URL = strings.TrimRight(e.URL, "/") + "/v3/" + s.projectID
		case v[1] != "3":
			continue
		}
		out = append(out, e)
	}
	return out
}

func (s *Session) named(kind string) []tokens.Endpoint {
	out := []tokens.Endpoint{}
	for _, one := range s.catalog {
		if one.Type != kind {
			continue
		}
		for _, e := range one.Endpoints {
			if e.RegionID == "" {
				e.RegionID = e.Region
			}
			if e.Interface == cmp.Or(s.login.Interface, "public") && e.RegionID != "" {
				out = append(out, e)
			}
		}
	}
	return out
}

// Regions are the ones this login can reach for a service.
func (s *Session) Regions(kind string) []string {
	out := []string{}
	for _, e := range s.ends(kind) {
		if !slices.Contains(out, e.RegionID) {
			out = append(out, e.RegionID)
		}
	}
	return out
}

// Unplaced says whether the cloud offers a service without saying in which
// region it is.
func (s *Session) Unplaced(kind string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.catalog, func(one tokens.CatalogEntry) bool {
		return one.Type == kind && slices.ContainsFunc(one.Endpoints, func(e tokens.Endpoint) bool { return e.Region == "" && e.RegionID == "" })
	})
}

// under is the version the library expects in front of a service's paths. The
// addresses of the others already carry theirs.
var under = map[string]string{Network: "v2.0/", ImageService: "v2/"}

// in is a service in a region. The address comes from the sign-in, so the
// library has no version to look up first.
func (s *Session) in(kind, region string) (*gophercloud.ServiceClient, error) {
	for _, e := range s.ends(kind) {
		if e.RegionID == region || e.Region == region {
			base := strings.TrimRight(e.URL, "/") + "/"
			version := under[kind]
			if strings.HasSuffix(base, "/"+version) {
				version = ""
			}
			return &gophercloud.ServiceClient{ProviderClient: s.cloud, Endpoint: base, ResourceBase: base + version, Type: kind}, nil
		}
	}
	return nil, protocol.Invalid("location", "This account cannot use %s for this.", region)
}

// refused turns what the library reports into an error Flui understands.
func refused(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var own *protocol.Error
	if errors.As(err, &own) {
		return own
	}
	var stuck *gophercloud.ErrUnableToReauthenticate
	if errors.As(err, &stuck) {
		return refused(ctx, stuck.ErrReauth)
	}
	var answer gophercloud.ErrUnexpectedResponseCode
	if errors.As(err, &answer) {
		return refusal(answer.Actual, answer.ResponseHeader, answer.Body)
	}
	var web *url.Error
	if errors.As(err, &web) {
		return rest.Unreached(err)
	}
	return protocol.Errorf(protocol.Unavailable, "The provider's answer could not be read.").From("", rest.Short(err.Error()))
}

// said finds the message in the shapes OpenStack services use.
func said(raw []byte) (code, message string) {
	var shapes map[string]json.RawMessage
	if json.Unmarshal(raw, &shapes) != nil {
		return "", ""
	}
	for name, one := range shapes {
		var inner struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		if json.Unmarshal(one, &inner) == nil && inner.Message != "" {
			if inner.Type != "" {
				name = inner.Type
			}
			return name, rest.Short(inner.Message)
		}
	}
	return "", ""
}

func refusal(status int, head http.Header, raw []byte) error {
	code, message := said(raw)
	low := strings.ToLower(code + " " + message)
	overQuota := strings.Contains(low, "quota") || code == "overLimit" && !strings.Contains(low, "rate")
	var e *protocol.Error
	switch {
	case status == 401:
		e = protocol.Errorf(protocol.InvalidCredentials, "The provider refused the username or the password.")
	case (status == 403 || status == 409 || status == 413) && overQuota:
		e = protocol.Errorf(protocol.Quota, "This account has reached a limit at the provider.")
		e.Limit = message
	case status == 403:
		e = protocol.Errorf(protocol.PermissionDenied, "This user may not do that at the provider.")
	case status == 404:
		e = protocol.Errorf(protocol.NotFound, "There is nothing with that id at the provider.")
	case status == 409:
		e = protocol.Errorf(protocol.Conflict, "The provider cannot do that while something else is going on.")
		e.Retryable = true
	case status == 429 || status == 413:
		e = protocol.Errorf(protocol.RateLimited, "The provider asked to slow down.")
		if d := rest.Wait(head); d > 0 {
			e = e.After(d)
		}
	case status == 400 || status == 422:
		e = protocol.Errorf(protocol.InvalidRequest, "The provider did not accept the request.")
	default:
		e = protocol.Errorf(protocol.Unavailable, "The provider had a problem.")
	}
	if code == "" {
		code = strconv.Itoa(status)
	}
	if message != "" && (e.Code == protocol.InvalidRequest || e.Code == protocol.Conflict || e.Code == protocol.PermissionDenied) {
		e.Message += " It said: " + message
	}
	return e.From(code, message)
}

// every follows a list to its end. The library would open the address each
// page gives for the next, whose host is often one the outside cannot reach,
// so only the marker is taken from it.
func every[T any](ctx context.Context, list func(marker string) pagination.Pager, extract func(pagination.Page) ([]T, error)) ([]T, error) {
	all, marker := []T{}, ""
	for range maxPages {
		next := ""
		err := list(marker).EachPage(ctx, func(_ context.Context, page pagination.Page) (bool, error) {
			items, err := extract(page)
			if err != nil {
				return false, err
			}
			all = append(all, items...)
			next, err = after(page)
			return false, err
		})
		if err != nil {
			return nil, refused(ctx, err)
		}
		if next == "" {
			return all, nil
		}
		marker = next
	}
	return nil, protocol.Errorf(protocol.Unavailable, "The provider's list never ended.")
}

// after is the marker of the page that follows, or nothing at the end.
func after(page pagination.Page) (string, error) {
	address, err := page.NextPageURL()
	if err != nil || address == "" {
		return "", err
	}
	u, err := url.Parse(address)
	if err != nil {
		return "", err
	}
	marker := u.Query().Get("marker")
	if marker == "" {
		return "", protocol.Errorf(protocol.Unavailable, "The provider's list goes on in a way Flui does not know.")
	}
	return marker, nil
}

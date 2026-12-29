// Package openstack speaks to an OpenStack cloud: one login that spans every
// region, and the few compute, network, volume and image calls Flui needs.
package openstack

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const (
	tokenMargin  = time.Minute
	maxPages     = 100
	Compute      = "compute"
	Network      = "network"
	BlockStorage = "volumev3"
	ImageService = "image"
)

// Login is a user of the cloud.
type Login struct {
	AuthURL, Username, Password string
	UserDomain, ProjectDomain   string
}

// Session is a login that worked. It is safe for calls at the same time.
type Session struct {
	login     Login
	mu        sync.Mutex
	token     string
	expires   time.Time
	catalog   []service
	projectID string
	project   string
	userID    string
}

type service struct {
	Type      string `json:"type"`
	Endpoints []struct {
		Interface string `json:"interface"`
		Region    string `json:"region"`
		RegionID  string `json:"region_id"`
		URL       string `json:"url"`
	} `json:"endpoints"`
}

var (
	sessionsMu sync.Mutex
	sessions   = map[[32]byte]*Session{}
)

// Open returns the session of a login, signing in when there is none. A
// changed password is another login.
func Open(ctx context.Context, l Login) (*Session, error) {
	key := sha256.Sum256([]byte(strings.Join([]string{l.AuthURL, l.UserDomain, l.ProjectDomain, l.Username, l.Password}, "\x00")))
	sessionsMu.Lock()
	s := sessions[key]
	if s == nil {
		s = &Session{login: l}
		sessions[key] = s
	}
	sessionsMu.Unlock()
	_, err := s.auth(ctx, "")
	return s, err
}

// ProjectID is the project everything belongs to.
func (s *Session) ProjectID() string { return s.projectID }

// ProjectName is its name.
func (s *Session) ProjectName() string { return s.project }

// UserID is the user that signed in.
func (s *Session) UserID() string { return s.userID }

// auth returns a token, signing in again when it is about to expire or is the
// one just refused.
func (s *Session) auth(ctx context.Context, refused string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && s.token != refused && time.Until(s.expires) > tokenMargin {
		return s.token, nil
	}
	if s.projectID == "" {
		if err := s.findProject(ctx); err != nil {
			return "", err
		}
	}
	token, said, err := s.signIn(ctx, map[string]any{"project": map[string]any{"id": s.projectID}})
	if err != nil {
		return "", err
	}
	s.token, s.expires, s.catalog, s.userID = token, said.Token.ExpiresAt, said.Token.Catalog, said.Token.User.ID
	return token, nil
}

type signedIn struct {
	Token struct {
		ExpiresAt time.Time `json:"expires_at"`
		Catalog   []service `json:"catalog"`
		User      struct {
			ID string `json:"id"`
		} `json:"user"`
	} `json:"token"`
}

// findProject asks which project the user can reach: a login is only good for
// calls once it names one.
func (s *Session) findProject(ctx context.Context) error {
	token, _, err := s.signIn(ctx, nil)
	if err != nil {
		return err
	}
	var out struct {
		Projects []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Enabled bool   `json:"enabled"`
		} `json:"projects"`
	}
	if _, err := s.send(ctx, token, http.MethodGet, s.login.AuthURL+"/auth/projects", nil, nil, &out); err != nil {
		return err
	}
	usable := out.Projects[:0]
	for _, p := range out.Projects {
		if p.Enabled {
			usable = append(usable, p)
		}
	}
	if len(usable) != 1 {
		return protocol.Invalid("username", "This user can reach %d active projects. Use one that belongs to exactly one project.", len(usable))
	}
	s.projectID, s.project = usable[0].ID, usable[0].Name
	return nil
}

func (s *Session) signIn(ctx context.Context, scope map[string]any) (string, *signedIn, error) {
	l := s.login
	auth := map[string]any{"identity": map[string]any{"methods": []string{"password"}, "password": map[string]any{
		"user": map[string]any{"name": l.Username, "password": l.Password, "domain": map[string]any{"name": l.UserDomain}}}}}
	if scope != nil {
		auth["scope"] = scope
	}
	var out signedIn
	head, err := s.send(ctx, "", http.MethodPost, l.AuthURL+"/auth/tokens", nil, map[string]any{"auth": auth}, &out)
	if err != nil {
		return "", nil, err
	}
	token := head.Get("X-Subject-Token")
	if token == "" {
		return "", nil, protocol.Errorf(protocol.Unavailable, "The provider accepted the sign-in but returned no token.")
	}
	return token, &out, nil
}

// Regions are the ones this login can reach for a service.
func (s *Session) Regions(kind string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for _, one := range s.catalog {
		if one.Type != kind {
			continue
		}
		for _, e := range one.Endpoints {
			region := e.RegionID
			if region == "" {
				region = e.Region
			}
			if e.Interface == "public" && region != "" && !slices.Contains(out, region) {
				out = append(out, region)
			}
		}
	}
	return out
}

func (s *Session) endpoint(kind, region string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, one := range s.catalog {
		if one.Type != kind {
			continue
		}
		for _, e := range one.Endpoints {
			if e.Interface == "public" && (e.RegionID == region || e.Region == region) {
				return strings.TrimRight(e.URL, "/"), nil
			}
		}
	}
	return "", protocol.Invalid("location", "This account cannot use %s for this.", region)
}

// Call is one request to a service in a region.
type Call struct {
	Service, Region, Method, Path string
	Head                          map[string]string
	Body, Out                     any
}

// Do sends a call. A token the provider no longer accepts is replaced once.
func (s *Session) Do(ctx context.Context, c Call) error {
	base, err := s.endpoint(c.Service, c.Region)
	if err != nil {
		return err
	}
	return s.DoURL(ctx, base+c.Path, c)
}

// DoURL is Do for an address already known.
func (s *Session) DoURL(ctx context.Context, address string, c Call) error {
	token, err := s.auth(ctx, "")
	if err != nil {
		return err
	}
	_, err = s.send(ctx, token, c.Method, address, c.Head, c.Body, c.Out)
	if protocol.Is(err, protocol.InvalidCredentials) {
		if token, err = s.auth(ctx, token); err != nil {
			return err
		}
		_, err = s.send(ctx, token, c.Method, address, c.Head, c.Body, c.Out)
	}
	return err
}

// Identity calls the sign-in service itself.
func (s *Session) Identity(ctx context.Context, method, path string, body, out any) error {
	return s.DoURL(ctx, s.login.AuthURL+path, Call{Method: method, Body: body, Out: out})
}

func (s *Session) send(ctx context.Context, token, method, address string, head map[string]string, body, out any) (http.Header, error) {
	all := map[string]string{}
	maps.Copy(all, head)
	if token != "" {
		all["X-Auth-Token"] = token
	}
	return rest.Send(ctx, rest.Request{Method: method, URL: address, Head: all, Body: body, Out: out, Refused: refusal})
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

func refusal(res *http.Response, raw []byte) error {
	code, message := said(raw)
	low := strings.ToLower(code + " " + message)
	overQuota := strings.Contains(low, "quota") || code == "overLimit" && !strings.Contains(low, "rate")
	var e *protocol.Error
	switch status := res.StatusCode; {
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
		if d := rest.Wait(res.Header); d > 0 {
			e = e.After(d)
		}
	case status == 400 || status == 422:
		e = protocol.Errorf(protocol.InvalidRequest, "The provider did not accept the request.")
	default:
		e = protocol.Errorf(protocol.Unavailable, "The provider had a problem.")
	}
	if code == "" {
		code = strconv.Itoa(res.StatusCode)
	}
	if message != "" && (e.Code == protocol.InvalidRequest || e.Code == protocol.Conflict || e.Code == protocol.PermissionDenied) {
		e.Message += " It said: " + message
	}
	return e.From(code, message)
}

type link struct {
	Rel  string `json:"rel"`
	Href string `json:"href"`
}

// pages follows a list to its end. Services differ only in the name of the
// list and of its links.
func pages[T any](ctx context.Context, s *Session, kind, region, path, name string) ([]T, error) {
	base, err := s.endpoint(kind, region)
	if err != nil {
		return nil, err
	}
	all, address := []T{}, base+path
	for range maxPages {
		var page map[string]json.RawMessage
		if err := s.DoURL(ctx, address, Call{Method: http.MethodGet, Out: &page}); err != nil {
			return nil, err
		}
		var items []T
		if err := json.Unmarshal(page[name], &items); err != nil {
			return nil, protocol.Errorf(protocol.Unavailable, "The provider's list could not be read.")
		}
		all = append(all, items...)
		query := next(page, name)
		if query == "" || len(items) == 0 {
			return all, nil
		}
		address = base + strings.SplitN(path, "?", 2)[0] + "?" + query
	}
	return nil, protocol.Errorf(protocol.Unavailable, "The provider's list never ended.")
}

// next returns the query of the following page. Only the query is taken: the
// link's host is often one the outside cannot reach.
func next(page map[string]json.RawMessage, name string) string {
	href := ""
	var links []link
	if json.Unmarshal(page[name+"_links"], &links) == nil {
		for _, l := range links {
			if l.Rel == "next" {
				href = l.Href
			}
		}
	}
	if href == "" {
		_ = json.Unmarshal(page["next"], &href)
	}
	if u, err := url.Parse(href); err == nil {
		return u.RawQuery
	}
	return ""
}

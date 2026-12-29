// Package openstack speaks to an OpenStack cloud: one login that spans every
// region, and the few compute, network, volume and image calls Flui needs.
package openstack

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/projects"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/tokens"
	"github.com/gophercloud/gophercloud/v2/pagination"
)

const (
	maxPages     = 100
	signInTime   = 20 * time.Second
	Compute      = "compute"
	Network      = "network"
	BlockStorage = "volumev3"
	ImageService = "image"
)

// Login is a user of the cloud.
type Login struct {
	AuthURL, Username, Password string
	UserDomain                  string
}

// Session is a login that worked. It is safe for calls at the same time.
type Session struct {
	login     Login
	cloud     *gophercloud.ProviderClient
	mu        sync.Mutex
	catalog   []tokens.CatalogEntry
	projectID string
	project   string
	userID    string
}

var (
	sessionsMu sync.Mutex
	sessions   = map[[32]byte]*Session{}
)

// Open returns the session of a login, signing in when there is none. A
// changed password is another login.
func Open(ctx context.Context, l Login) (*Session, error) {
	key := sha256.Sum256([]byte(strings.Join([]string{l.AuthURL, l.UserDomain, l.Username, l.Password}, "\x00")))
	sessionsMu.Lock()
	s := sessions[key]
	if s == nil {
		s = &Session{login: l, cloud: client()}
		s.cloud.UseTokenLock()
		s.cloud.ReauthFunc = s.signIn
		sessions[key] = s
	}
	sessionsMu.Unlock()
	if s.cloud.Token() != "" {
		return s, nil
	}
	return s, s.cloud.Reauthenticate(ctx, "")
}

// client sends each call once: the library only repeats one when it is given
// a RetryFunc or a RetryBackoffFunc. The exception is a refused token, which
// it replaces through ReauthFunc.
func client() *gophercloud.ProviderClient {
	return &gophercloud.ProviderClient{HTTPClient: *rest.Web}
}

// ProjectID is the project everything belongs to.
func (s *Session) ProjectID() string { s.mu.Lock(); defer s.mu.Unlock(); return s.projectID }

// ProjectName is its name.
func (s *Session) ProjectName() string { s.mu.Lock(); defer s.mu.Unlock(); return s.project }

// UserID is the user that signed in.
func (s *Session) UserID() string { s.mu.Lock(); defer s.mu.Unlock(); return s.userID }

func identity(p *gophercloud.ProviderClient, address string) *gophercloud.ServiceClient {
	return &gophercloud.ServiceClient{ProviderClient: p, Endpoint: address + "/", Type: "identity"}
}

// signIn gets a new token. Every call that needs one waits for the same
// sign-in, so it does not end with the call that happened to start it.
func (s *Session) signIn(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), signInTime)
	defer cancel()
	err := s.enter(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		return protocol.Errorf(protocol.Unavailable, "The provider did not answer the sign-in in time.")
	}
	return err
}

// enter asks with a client of its own, because the session's waits for this
// to end.
func (s *Session) enter(ctx context.Context) error {
	project := s.ProjectID()
	if project == "" {
		found, err := s.findProject(ctx)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.projectID, s.project = found.ID, found.Name
		s.mu.Unlock()
		project = found.ID
	}
	token, said, err := s.token(ctx, project)
	if err != nil {
		return err
	}
	catalog, err := said.ExtractServiceCatalog()
	if err != nil {
		return refused(ctx, err)
	}
	user, err := said.ExtractUser()
	if err != nil {
		return refused(ctx, err)
	}
	if user == nil {
		return protocol.Errorf(protocol.Unavailable, "The provider accepted the sign-in but did not say who signed in.")
	}
	s.mu.Lock()
	s.catalog, s.userID = catalog.Entries, user.ID
	s.mu.Unlock()
	s.cloud.SetToken(token)
	return nil
}

func (s *Session) token(ctx context.Context, project string) (string, tokens.CreateResult, error) {
	l := s.login
	said := tokens.Create(ctx, identity(client(), l.AuthURL), &gophercloud.AuthOptions{
		Username: l.Username, Password: l.Password, DomainName: l.UserDomain, Scope: scope(project)})
	if said.Err != nil {
		return "", said, refused(ctx, said.Err)
	}
	token := said.Header.Get("X-Subject-Token")
	if token == "" {
		return "", said, protocol.Errorf(protocol.Unavailable, "The provider accepted the sign-in but returned no token.")
	}
	return token, said, nil
}

func scope(project string) *gophercloud.AuthScope {
	if project == "" {
		return nil
	}
	return &gophercloud.AuthScope{ProjectID: project}
}

// findProject asks which project the user can reach: a login is only good for
// calls once it names one.
func (s *Session) findProject(ctx context.Context) (projects.Project, error) {
	token, _, err := s.token(ctx, "")
	if err != nil {
		return projects.Project{}, err
	}
	p := client()
	p.SetToken(token)
	page, err := projects.ListAvailable(identity(p, s.login.AuthURL)).AllPages(ctx)
	if err != nil {
		return projects.Project{}, refused(ctx, err)
	}
	usable, err := projects.ExtractProjects(page)
	if err != nil {
		return projects.Project{}, refused(ctx, err)
	}
	usable = slices.DeleteFunc(usable, func(p projects.Project) bool { return !p.Enabled })
	if len(usable) != 1 {
		return projects.Project{}, protocol.Invalid("username", "This user can reach %d active projects. Use one that belongs to exactly one project.", len(usable))
	}
	return usable[0], nil
}

// ends are the public addresses of a service, by region.
func (s *Session) ends(kind string) []tokens.Endpoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []tokens.Endpoint{}
	for _, one := range s.catalog {
		if one.Type != kind {
			continue
		}
		for _, e := range one.Endpoints {
			if e.RegionID == "" {
				e.RegionID = e.Region
			}
			if e.Interface == "public" && e.RegionID != "" {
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

// under is the version the library expects in front of a service's paths. The
// addresses of the others already carry theirs.
var under = map[string]string{Network: "v2.0/", ImageService: "v2/"}

// in is a service in a region. The address comes from the sign-in, so the
// library has no version to look up first.
func (s *Session) in(kind, region string) (*gophercloud.ServiceClient, error) {
	for _, e := range s.ends(kind) {
		if e.RegionID == region || e.Region == region {
			base := strings.TrimRight(e.URL, "/") + "/"
			return &gophercloud.ServiceClient{ProviderClient: s.cloud, Endpoint: base, ResourceBase: base + under[kind], Type: kind}, nil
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

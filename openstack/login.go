package openstack

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/projects"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/tokens"
)

const signInTime = 20 * time.Second

// Login is a user of the cloud, or an application credential of one.
type Login struct {
	AuthURL, Username, Password string
	UserDomain                  string
	UserID, UserDomainID        string
	// The project is looked for when none is named here.
	ProjectID, ProjectName         string
	ProjectDomain, ProjectDomainID string
	// An application credential belongs to one project, and names it itself. By
	// its name alone it needs the user too.
	AppCredentialID, AppCredentialName string
	AppCredentialSecret                string
	// Interface is which of the addresses of a service to use: the public one
	// when it is empty.
	Interface string
	// Web sends the calls instead of the usual client.
	Web *http.Client
	// Several says what to do with a user of more than one project.
	Several func(names []string) error
}

// key tells one login from another. A changed password is another login.
func (l Login) key() [32]byte {
	return sha256.Sum256([]byte(strings.Join([]string{l.AuthURL, l.UserDomain, l.Username, l.Password, l.UserID, l.UserDomainID,
		l.ProjectID, l.ProjectName, l.ProjectDomain, l.ProjectDomainID, l.AppCredentialID, l.AppCredentialName, l.AppCredentialSecret,
		l.Interface, fmt.Sprintf("%p", l.Web)}, "\x00")))
}

// application says whether this is an application credential.
func (l Login) application() bool { return l.AppCredentialID != "" || l.AppCredentialName != "" }

// options are what the sign-in sends. An id says everything about what it
// names, so nothing may go beside it.
func (l Login) options(scope *gophercloud.AuthScope) *gophercloud.AuthOptions {
	if l.AppCredentialID != "" {
		return &gophercloud.AuthOptions{ApplicationCredentialID: l.AppCredentialID, ApplicationCredentialSecret: l.AppCredentialSecret}
	}
	o := &gophercloud.AuthOptions{Username: l.Username, DomainName: l.UserDomain}
	if l.UserDomainID != "" {
		o.DomainName, o.DomainID = "", l.UserDomainID
	}
	if l.UserID != "" {
		o = &gophercloud.AuthOptions{UserID: l.UserID}
	}
	if l.AppCredentialName != "" {
		o.ApplicationCredentialName, o.ApplicationCredentialSecret = l.AppCredentialName, l.AppCredentialSecret
		return o
	}
	o.Password, o.Scope = l.Password, scope
	return o
}

// scope is the project the login names, or nothing.
func (l Login) scope() *gophercloud.AuthScope {
	switch {
	case l.ProjectID != "":
		return &gophercloud.AuthScope{ProjectID: l.ProjectID}
	case l.ProjectName != "" && l.ProjectDomainID != "":
		return &gophercloud.AuthScope{ProjectName: l.ProjectName, DomainID: l.ProjectDomainID}
	case l.ProjectName != "" && l.ProjectDomain == "" && l.UserDomainID != "":
		return &gophercloud.AuthScope{ProjectName: l.ProjectName, DomainID: l.UserDomainID}
	case l.ProjectName != "":
		return &gophercloud.AuthScope{ProjectName: l.ProjectName, DomainName: cmp.Or(l.ProjectDomain, l.UserDomain)}
	}
	return nil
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
	roles     []string
	// plain are the regions whose compute service is too old to say more about
	// its machine types.
	plain map[string]bool
}

var (
	sessionsMu sync.Mutex
	sessions   = map[[32]byte]*Session{}
)

// Open returns the session of a login, signing in when there is none.
func Open(ctx context.Context, l Login) (*Session, error) {
	key := l.key()
	sessionsMu.Lock()
	s := sessions[key]
	if s == nil {
		s = &Session{login: l, cloud: l.client(), plain: map[string]bool{}}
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
func (l Login) client() *gophercloud.ProviderClient {
	return &gophercloud.ProviderClient{HTTPClient: *cmp.Or(l.Web, rest.Web)}
}

// ProjectID is the project everything belongs to.
func (s *Session) ProjectID() string { s.mu.Lock(); defer s.mu.Unlock(); return s.projectID }

// ProjectName is its name.
func (s *Session) ProjectName() string { s.mu.Lock(); defer s.mu.Unlock(); return s.project }

// UserID is the user that signed in.
func (s *Session) UserID() string { s.mu.Lock(); defer s.mu.Unlock(); return s.userID }

// Roles are the names of what the user may be in the project.
func (s *Session) Roles() []string { s.mu.Lock(); defer s.mu.Unlock(); return s.roles }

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
	scope := s.login.scope()
	if project := s.ProjectID(); project != "" {
		scope = &gophercloud.AuthScope{ProjectID: project}
	} else if scope == nil && !s.login.application() {
		found, err := s.findProject(ctx)
		if err != nil {
			return err
		}
		s.belongs(found.ID, found.Name)
		scope = &gophercloud.AuthScope{ProjectID: found.ID}
	}
	token, said, err := s.token(ctx, scope)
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
	if err := s.learnProject(ctx, said); err != nil {
		return err
	}
	// Only used to warn, so a list written in another way stops nothing.
	roles, _ := said.ExtractRoles()
	names := make([]string, 0, len(roles))
	for _, r := range roles {
		names = append(names, r.Name)
	}
	s.mu.Lock()
	s.catalog, s.userID, s.roles = catalog.Entries, user.ID, names
	s.mu.Unlock()
	s.cloud.SetToken(token)
	return nil
}

// learnProject is for a sign-in that did not name its project.
func (s *Session) learnProject(ctx context.Context, said tokens.CreateResult) error {
	if s.ProjectID() != "" {
		return nil
	}
	project, err := said.ExtractProject()
	if err != nil {
		return refused(ctx, err)
	}
	if project == nil || project.ID == "" {
		return protocol.Errorf(protocol.Unavailable, "The provider accepted the sign-in but did not say for which project.")
	}
	s.belongs(project.ID, project.Name)
	return nil
}

func (s *Session) belongs(id, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projectID, s.project = id, name
}

func (s *Session) token(ctx context.Context, scope *gophercloud.AuthScope) (string, tokens.CreateResult, error) {
	said := tokens.Create(ctx, identity(s.login.client(), s.login.AuthURL), s.login.options(scope))
	if said.Err != nil {
		err := refused(ctx, said.Err)
		if s.login.application() && protocol.Is(err, protocol.InvalidCredentials) {
			err = protocol.Errorf(protocol.InvalidCredentials, "The application credential was not accepted. It may have been deleted, or its last day may have passed.")
		}
		return "", said, err
	}
	token := said.Header.Get("X-Subject-Token")
	if token == "" {
		return "", said, protocol.Errorf(protocol.Unavailable, "The provider accepted the sign-in but returned no token.")
	}
	return token, said, nil
}

// findProject asks which project the user can reach: a login is only good for
// calls once it names one.
func (s *Session) findProject(ctx context.Context) (projects.Project, error) {
	token, _, err := s.token(ctx, nil)
	if err != nil {
		return projects.Project{}, err
	}
	p := s.login.client()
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
		if s.login.Several != nil {
			names := make([]string, 0, len(usable))
			for _, p := range usable {
				names = append(names, p.Name)
			}
			return projects.Project{}, s.login.Several(names)
		}
		return projects.Project{}, protocol.Invalid("username", "This user can reach %d active projects. Use one that belongs to exactly one project.", len(usable))
	}
	return usable[0], nil
}

package openstack

import (
	"cmp"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
	"go.yaml.in/yaml/v3"
)

const usualDomain = "Default"

// file is a clouds.yaml.
type file struct {
	Clouds map[string]entry `yaml:"clouds"`
}

type entry struct {
	Profile      string `yaml:"profile"`
	AuthType     string `yaml:"auth_type"`
	Interface    string `yaml:"interface"`
	EndpointType string `yaml:"endpoint_type"`
	Auth         auth   `yaml:"auth"`
}

// auth is who signs in, in either of the two files.
type auth struct {
	AuthURL           string `yaml:"auth_url"`
	CredentialID      string `yaml:"application_credential_id"`
	CredentialName    string `yaml:"application_credential_name"`
	CredentialSecret  string `yaml:"application_credential_secret"`
	Username          string `yaml:"username"`
	Password          string `yaml:"password"`
	UserID            string `yaml:"user_id"`
	UserDomainName    string `yaml:"user_domain_name"`
	UserDomainID      string `yaml:"user_domain_id"`
	ProjectID         string `yaml:"project_id"`
	ProjectName       string `yaml:"project_name"`
	ProjectDomainName string `yaml:"project_domain_name"`
	ProjectDomainID   string `yaml:"project_domain_id"`
}

func unreadable() error {
	e := protocol.Errorf(protocol.InvalidCredentials, "This is neither a clouds.yaml nor an openrc file. Download one of them from the cloud and choose it here.")
	e.Field = "credentials"
	return e
}

func bad(format string, args ...any) error { return protocol.Invalid("credentials", format, args...) }

// read turns the file a person downloaded into a login.
func read(text, password string) (cloud.Login, error) {
	one, err := entry{}, error(nil)
	if shell.MatchString(text) {
		one = fromShell(text)
	} else if one, err = fromYAML(text); err != nil {
		return cloud.Login{}, err
	}
	return one.login(strings.TrimSpace(password))
}

func fromYAML(text string) (entry, error) {
	var f file
	if yaml.Unmarshal([]byte(text), &f) != nil || len(f.Clouds) == 0 {
		return entry{}, unreadable()
	}
	names := slices.Sorted(maps.Keys(f.Clouds))
	if len(names) > 1 {
		return entry{}, bad("This file has more than one cloud: %s. Leave only the one Flui should use.", strings.Join(names, ", "))
	}
	return f.Clouds[names[0]], nil
}

var (
	shell     = regexp.MustCompile(`(?m)^\s*(?:export\s+)?OS_[A-Z_]+=`)
	setting   = regexp.MustCompile(`^\s*(?:export\s+)?(OS_[A-Z_]+)=(.*)$`)
	otherwise = regexp.MustCompile(`^\$\{\w+:?-(.*)\}$`)
	expansion = regexp.MustCompile(`(^|[^\\])\$`)
	unescape  = strings.NewReplacer(`\"`, `"`, `\$`, "$", "\\`", "`", `\\`, `\`)
)

// fromShell reads an openrc file without running it.
func fromShell(text string) entry {
	set := map[string]string{}
	for line := range strings.Lines(text) {
		if m := setting.FindStringSubmatch(strings.TrimRight(line, "\r\n")); m != nil {
			set[m[1]] = value(m[2])
		}
	}
	return entry{AuthType: set["OS_AUTH_TYPE"], Interface: set["OS_INTERFACE"], EndpointType: set["OS_ENDPOINT_TYPE"], Auth: auth{
		AuthURL: set["OS_AUTH_URL"], CredentialID: set["OS_APPLICATION_CREDENTIAL_ID"], CredentialName: set["OS_APPLICATION_CREDENTIAL_NAME"],
		CredentialSecret: set["OS_APPLICATION_CREDENTIAL_SECRET"], Username: set["OS_USERNAME"], Password: set["OS_PASSWORD"], UserID: set["OS_USER_ID"],
		UserDomainName: set["OS_USER_DOMAIN_NAME"], UserDomainID: set["OS_USER_DOMAIN_ID"],
		ProjectID: cmp.Or(set["OS_PROJECT_ID"], set["OS_TENANT_ID"]), ProjectName: cmp.Or(set["OS_PROJECT_NAME"], set["OS_TENANT_NAME"]),
		ProjectDomainName: set["OS_PROJECT_DOMAIN_NAME"], ProjectDomainID: set["OS_PROJECT_DOMAIN_ID"]}}
}

// value is what a shell would put in a variable, as far as it can be known
// without one. What comes from another variable is left empty, except for the
// value written for when that one is missing.
func value(raw string) string {
	raw = strings.TrimSpace(raw)
	if m := otherwise.FindStringSubmatch(raw); m != nil {
		return value(m[1])
	}
	if after, quoted := strings.CutPrefix(raw, "'"); quoted {
		inner, _, _ := strings.Cut(after, "'")
		return inner
	}
	if strings.HasPrefix(raw, `"`) {
		end := 1
		for end < len(raw) && raw[end] != '"' {
			if raw[end] == '\\' {
				end++
			}
			end++
		}
		inner := raw[1:min(end, len(raw))]
		if m := otherwise.FindStringSubmatch(inner); m != nil {
			return value(m[1])
		}
		if expansion.MatchString(inner) {
			return ""
		}
		return unescape.Replace(inner)
	}
	raw, _, _ = strings.Cut(raw, " ")
	raw = strings.TrimRight(raw, ";")
	if expansion.MatchString(raw) {
		return ""
	}
	return unescape.Replace(raw)
}

func (e entry) login(password string) (cloud.Login, error) {
	a := e.Auth
	address, err := e.address()
	if err != nil {
		return cloud.Login{}, err
	}
	way := strings.TrimSuffix(cmp.Or(e.Interface, e.EndpointType, "public"), "URL")
	if !slices.Contains([]string{"public", "internal", "admin"}, way) {
		return cloud.Login{}, bad("This file asks for the %q addresses of the cloud, which Flui does not know. They are public or internal.", way)
	}
	l := cloud.Login{AuthURL: address, Interface: way, UserID: a.UserID, UserDomainID: a.UserDomainID, Several: several}
	if a.UserID == "" {
		l.Username = a.Username
		if a.UserDomainID == "" {
			l.UserDomain = cmp.Or(a.UserDomainName, usualDomain)
		}
	}
	nobody := a.UserID == "" && a.Username == ""
	if a.CredentialID != "" || a.CredentialName != "" || e.AuthType == "v3applicationcredential" {
		return e.application(l, nobody)
	}
	if !slices.Contains([]string{"", "password", "v3password"}, e.AuthType) {
		return cloud.Login{}, bad("Flui cannot sign in this way yet. Create an application credential, or use a user and a password.")
	}
	if nobody {
		return cloud.Login{}, unreadable()
	}
	if l.Password = cmp.Or(password, a.Password); l.Password == "" {
		return cloud.Login{}, protocol.Invalid("password", "This file is of a user and does not hold the password. Write it in Password.")
	}
	l.ProjectID = a.ProjectID
	if a.ProjectID == "" {
		l.ProjectName, l.ProjectDomain, l.ProjectDomainID = a.ProjectName, a.ProjectDomainName, a.ProjectDomainID
	}
	return l, nil
}

// application signs in with an application credential. By its name alone it is
// known only together with its user.
func (e entry) application(l cloud.Login, nobody bool) (cloud.Login, error) {
	a := e.Auth
	if a.CredentialSecret == "" || a.CredentialID == "" && (a.CredentialName == "" || nobody) {
		return cloud.Login{}, bad("Part of the application credential is missing in this file. Download the file again from Application Credentials, right after creating it.")
	}
	l.AppCredentialID, l.AppCredentialName, l.AppCredentialSecret = a.CredentialID, a.CredentialName, a.CredentialSecret
	return l, nil
}

func several(names []string) error {
	if len(names) == 0 {
		return bad("This user can sign in but belongs to no active project. Give it a role in one.")
	}
	return bad("This user belongs to more than one project: %s. Choose the one for Flui in the cloud, then download the file again.", strings.Join(names, ", "))
}

// address is where to sign in, with the version Flui speaks.
func (e entry) address() (string, error) {
	text := strings.TrimRight(strings.TrimSpace(e.Auth.AuthURL), "/")
	if text == "" && e.Profile != "" {
		return "", bad("This file does not say the address of the cloud. Download the openrc file instead.")
	}
	if text == "" {
		return "", unreadable()
	}
	u, err := url.Parse(text)
	if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", bad("The address of the cloud in this file is not valid.")
	}
	if !rest.Private(text) {
		return "", bad("%s", inTheClear)
	}
	switch {
	case strings.HasSuffix(u.Path, "/v2.0"):
		return "", bad("This file signs in the old way (v2.0), which Flui does not know. Download the one for version 3.")
	case !strings.HasSuffix(u.Path, "/v3"):
		text += "/v3"
	}
	return text, nil
}

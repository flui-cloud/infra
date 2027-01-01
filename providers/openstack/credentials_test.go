package openstack

import (
	"strings"
	"testing"

	"github.com/flui-cloud/infra/protocol"
)

// The four files are as the templates of the OpenStack dashboard write them.
const (
	appYAML = `# This is a clouds.yaml file, which can be used by OpenStack tools as a source
# of configuration on how to connect to a cloud.
clouds:
  openstack:
    auth:
      auth_url: https://cloud.example:5000
      application_credential_id: "app-1"
      application_credential_secret: "s3cr3t"
    region_name: "RegionOne"
    interface: "public"
    identity_api_version: 3
    auth_type: "v3applicationcredential"
`
	appShell = `#!/usr/bin/env bash

export OS_AUTH_TYPE=v3applicationcredential
export OS_AUTH_URL=https://cloud.example:5000
export OS_IDENTITY_API_VERSION=3
export OS_REGION_NAME="RegionOne"
export OS_INTERFACE=public
export OS_APPLICATION_CREDENTIAL_ID=app-1
export OS_APPLICATION_CREDENTIAL_SECRET=s3cr3t
`
	userYAML = `clouds:
  openstack:
    auth:
      auth_url: https://cloud.example/identity/v3
      username: "ada"
      project_id: 0a1b
      project_name: "work"
      user_domain_name: "Staff"
    region_name: "RegionOne"
    interface: "internal"
    identity_api_version: 3
`
	userShell = `export OS_AUTH_URL=https://cloud.example/identity/v3
export OS_PROJECT_ID=0a1b
export OS_PROJECT_NAME="work"
export OS_USER_DOMAIN_NAME="Staff"
if [ -z "$OS_USER_DOMAIN_NAME" ]; then unset OS_USER_DOMAIN_NAME; fi
unset OS_TENANT_ID
export OS_USERNAME="ada"
echo "Please enter your OpenStack Password for project $OS_PROJECT_NAME as user $OS_USERNAME: "
read -sr OS_PASSWORD_INPUT
export OS_PASSWORD=$OS_PASSWORD_INPUT
export OS_INTERFACE=internal
`
	// tenantShell is how a large public cloud writes its own, from memory: it
	// still has to be compared with a downloaded one.
	tenantShell = `#!/bin/bash
export OS_AUTH_URL=https://auth.cloud.example/v3
export OS_IDENTITY_API_VERSION=3
export OS_USER_DOMAIN_NAME=${OS_USER_DOMAIN_NAME:-"Default"}
export OS_PROJECT_DOMAIN_NAME=${OS_PROJECT_DOMAIN_NAME:-"Default"}
export OS_TENANT_ID=0a1b
export OS_TENANT_NAME="123456"
export OS_USERNAME="user-x"
echo "Please enter your OpenStack Password: "
read -sr OS_PASSWORD_INPUT
export OS_PASSWORD=$OS_PASSWORD_INPUT
export OS_REGION_NAME="GRA11"
if [ -z "$OS_REGION_NAME" ]; then unset OS_REGION_NAME; fi
`
)

func TestReadTheFilesOfTheDashboard(t *testing.T) {
	for name, text := range map[string]string{"yaml": appYAML, "shell": appShell, "windows": strings.ReplaceAll(appShell, "\n", "\r\n")} {
		l, err := read(text, "")
		if err != nil || l.AuthURL != "https://cloud.example:5000/v3" || l.AppCredentialID != "app-1" || l.AppCredentialSecret != "s3cr3t" || l.Interface != "public" || l.Password != "" {
			t.Errorf("%s: %+v %v", name, l, err)
		}
	}
	for name, text := range map[string]string{"yaml": userYAML, "shell": userShell} {
		l, err := read(text, " pass word ")
		if err != nil || l.AuthURL != "https://cloud.example/identity/v3" || l.Username != "ada" || l.UserDomain != "Staff" || l.ProjectID != "0a1b" || l.ProjectName != "" ||
			l.Interface != "internal" || l.Password != "pass word" {
			t.Errorf("%s: %+v %v", name, l, err)
		}
		if _, err := read(text, ""); !protocol.Is(err, protocol.InvalidRequest) || !strings.Contains(err.Error(), "does not hold the password") {
			t.Errorf("%s without a password: %v", name, err)
		}
	}
	l, err := read(tenantShell, "p")
	if err != nil || l.ProjectID != "0a1b" || l.UserDomain != "Default" || l.Username != "user-x" {
		t.Errorf("%+v %v", l, err)
	}
}

func TestReadSaysWhatIsWrong(t *testing.T) {
	edit := func(text string, pairs ...string) string { return strings.NewReplacer(pairs...).Replace(text) }
	for name, one := range map[string]struct {
		text, says string
		code       protocol.Code
	}{
		"nothing":            {"", "neither a clouds.yaml nor an openrc", protocol.InvalidCredentials},
		"another text":       {"hello there", "neither a clouds.yaml nor an openrc", protocol.InvalidCredentials},
		"broken yaml":        {"clouds: [", "neither a clouds.yaml nor an openrc", protocol.InvalidCredentials},
		"no address":         {edit(appYAML, "auth_url: https://cloud.example:5000", "x: y"), "neither a clouds.yaml nor an openrc", protocol.InvalidCredentials},
		"a profile":          {edit(appYAML, "auth:", "profile: somewhere\n    auth:", "auth_url: https://cloud.example:5000", "x: y"), "Download the openrc file instead", protocol.InvalidRequest},
		"two clouds":         {appYAML + "  another:\n    auth:\n      auth_url: https://b.example\n", "more than one cloud: another, openstack", protocol.InvalidRequest},
		"no secret":          {edit(appYAML, `application_credential_secret: "s3cr3t"`, "x: y"), "right after creating it", protocol.InvalidRequest},
		"a name and no user": {edit(appYAML, "application_credential_id", "application_credential_name"), "right after creating it", protocol.InvalidRequest},
		"another sign-in":    {edit(appShell, "v3applicationcredential", "v3oidcclientcredentials", "APPLICATION_", "OTHER_"), "cannot sign in this way yet", protocol.InvalidRequest},
		"in the clear":       {edit(appYAML, "https:", "http:"), "without encryption", protocol.InvalidRequest},
		"the old way":        {edit(userYAML, "identity/v3", "v2.0"), "the old way", protocol.InvalidRequest},
		"a strange address":  {edit(appYAML, "https://cloud.example:5000", "https://me@cloud.example"), "not valid", protocol.InvalidRequest},
		"another interface":  {edit(appYAML, `interface: "public"`, `interface: "secret"`), "does not know", protocol.InvalidRequest},
	} {
		if _, err := read(one.text, "p"); !protocol.Is(err, one.code) || !strings.Contains(err.Error(), one.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestReadAcceptsACredentialByName(t *testing.T) {
	l, err := read(strings.NewReplacer(`application_credential_id: "app-1"`, "application_credential_name: flui\n      username: ada").Replace(appYAML), "")
	if err != nil || l.AppCredentialName != "flui" || l.Username != "ada" || l.UserDomain != "Default" {
		t.Errorf("%+v %v", l, err)
	}
}

func TestValueOfAShell(t *testing.T) {
	for raw, want := range map[string]string{
		`plain`: "plain", `"two words"`: "two words", `'single $x'`: "single $x", `"a\"b\$c\\d"`: `a"b$c\d`, `$OTHER`: "", `"$OTHER"`: "", `"${OTHER}"`: "",
		`${X:-"Default"}`: "Default", `"${X:-Default}"`: "Default", `plain # a comment`: "plain", `"quoted" # a comment`: "quoted", `plain;`: "plain", ``: "", `"`: "",
	} {
		if got := value(raw); got != want {
			t.Errorf("%s read as %q", raw, got)
		}
	}
}

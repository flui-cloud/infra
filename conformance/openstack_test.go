package conformance

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/protocol"
)

var swift = map[string]string{"paceText": "10ms", "settleText": "400ms", "calmText": "10ms"}

// appFile is what the dashboard of a cloud lets one download for an application
// credential.
const appFile = `# This is a clouds.yaml file, which can be used by OpenStack tools as a source
# of configuration on how to connect to a cloud.
clouds:
  openstack:
    auth:
      auth_url: %s/identity
      application_credential_id: "app-credential-1"
      application_credential_secret: "fake-app-secret-9876543210"
    region_name: "RegionOne"
    interface: "public"
    identity_api_version: 3
    auth_type: "v3applicationcredential"
`

// userFile is the openrc of a user, which holds no password.
const userFile = `#!/usr/bin/env bash
export OS_AUTH_URL=%s/identity/v3
export OS_PROJECT_ID=0a1b2c3d4e5f
export OS_PROJECT_NAME="flui tests"
export OS_USER_DOMAIN_NAME="Default"
if [ -z "$OS_USER_DOMAIN_NAME" ]; then unset OS_USER_DOMAIN_NAME; fi
export OS_PROJECT_DOMAIN_ID="default"
unset OS_TENANT_ID
unset OS_TENANT_NAME
export OS_USERNAME="user-fake"
echo "Please enter your OpenStack Password for project $OS_PROJECT_NAME as user $OS_USERNAME: "
read -sr OS_PASSWORD_INPUT
export OS_PASSWORD=$OS_PASSWORD_INPUT
export OS_REGION_NAME="RegionOne"
if [ -z "$OS_REGION_NAME" ]; then unset OS_REGION_NAME; fi
export OS_INTERFACE=public
export OS_IDENTITY_API_VERSION=3
`

func genericCloud(t *testing.T, o fakeopenstack.Options, file string) (*fakeopenstack.Cloud, *protocol.Connection) {
	c := fakeopenstack.Generic(o)
	server := httptest.NewServer(c)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	secrets := map[string]string{"credentials": fmt.Sprintf(file, server.URL)}
	if file == userFile {
		secrets["password"] = fakeopenstack.Password
	}
	return c, &protocol.Connection{ID: "c1", Secrets: secrets, Settings: map[string]string{}}
}

// shared is a cloud whose public network servers can join themselves, and where
// there are no routers.
func shared() fakeopenstack.Options {
	return fakeopenstack.Options{Outsides: []fakeopenstack.Outside{{ID: fakeopenstack.Outer, Name: "Ext-Net", Shared: true}}, Lacks: []string{"router"}}
}

var (
	genericServer = contract.CreateServerParams{Name: "node-1", Machine: "m1.medium", Location: "RegionOne", Image: contract.Image{OS: "ubuntu", Version: "24.04"},
		SSHKeys:   []contract.ServerKey{{Name: "flui-abc", PublicKey: "ssh-ed25519 AAAAC3Nza flui"}},
		Networks:  []contract.ServerNetwork{{Ref: contract.Ref{ID: fakeopenstack.Standing, Location: "RegionOne"}}},
		Bootstrap: &contract.Bootstrap{Script: "#!/bin/bash\necho hello\n"},
		Volumes:   []contract.VolumeToCreate{{Role: "shared", Name: "node-1-shared", SizeGb: 20}, {Role: "data", Name: "node-1-data", SizeGb: 10}}}
	genericNetwork = contract.CreateNetworkParams{Name: "net-1", Range: "10.0.0.0/16", Location: "RegionOne",
		Subnets: []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "RegionOne"}, {Range: "10.0.2.0/24", Location: "RegionOne"}}}
)

// fromVolume is a server whose machine type has no disk of its own.
func fromVolume() contract.CreateServerParams {
	p := genericServer
	p.Machine, p.Volumes = "b.medium", p.Volumes[:1]
	return p
}

func TestOpenStack(t *testing.T) {
	path := build(t, "flui-provider-openstack", swift)
	silent := shared()
	silent.Lacks = append(silent.Lacks, "standard-attr-description")
	tagged := fakeopenstack.Options{Lacks: []string{"standard-attr-description"}}
	for _, one := range []struct {
		name      string
		options   fakeopenstack.Options
		file      string
		creations []Creation
	}{
		{"floating, application credential", fakeopenstack.Options{}, appFile, []Creation{
			{Method: "servers.create", Named: true, Things: 4, Params: genericServer},
			{Method: "networks.create", Named: true, Things: 5, Params: genericNetwork},
		}},
		{"direct, user", shared(), userFile, []Creation{
			{Method: "servers.create", Named: true, Things: 3, Params: genericServer},
			{Method: "networks.create", Named: true, Things: 4, Params: genericNetwork},
		}},
		{"system on a volume", fakeopenstack.Options{}, appFile, []Creation{{Method: "servers.create", Named: true, Things: 4, Params: fromVolume()}}},
		{"no descriptions", tagged, appFile, []Creation{
			{Method: "servers.create", Named: true, Things: 4, Params: genericServer},
			{Method: "networks.create", Named: true, Things: 5, Params: genericNetwork},
		}},
		{"no descriptions, direct", silent, userFile, []Creation{{Method: "networks.create", Named: true, Things: 4, Params: genericNetwork}}},
	} {
		t.Run(strings.ReplaceAll(one.name, ",", ""), func(t *testing.T) {
			t.Parallel()
			Run(t, Subject{
				Path: path, Hidden: 150 * time.Millisecond, Secrets: []string{fakeopenstack.Password, fakeopenstack.AppSecret}, Creations: one.creations,
				New: func(t *testing.T) (World, *protocol.Connection) {
					c, conn := genericCloud(t, one.options, one.file)
					return openstackWorld{c}, conn
				},
			})
		})
	}
}

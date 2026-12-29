package conformance

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/protocol"
)

type openstackWorld struct{ *fakeopenstack.Cloud }

func (w openstackWorld) SetFaults(f Faults) {
	w.Cloud.SetFaults(fakeopenstack.Faults{HangAtWrite: f.HangAtWrite, FailAtWrite: f.FailAtWrite, Hidden: f.Hidden, Ready: 20 * time.Millisecond})
}

// hurried makes the module wait milliseconds where OVHcloud needs seconds.
var hurried = map[string]string{"paceText": "10ms", "settleText": "400ms", "bootText": "200ms", "crashText": "60ms", "calmText": "10ms"}

func openstackAccount(t *testing.T) (*fakeopenstack.Cloud, *protocol.Connection) {
	c := fakeopenstack.New()
	server := httptest.NewServer(c)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	return c, &protocol.Connection{ID: "c1", Secrets: map[string]string{"password": fakeopenstack.Password},
		Settings: map[string]string{"username": fakeopenstack.Username, "authUrl": server.URL + "/v3"}}
}

var ovhServer = contract.CreateServerParams{Name: "node-1", Machine: "d2-4", Location: "GRA", Image: contract.Image{OS: "ubuntu", Version: "24.04"},
	SSHKeys:   []contract.ServerKey{{Name: "flui-abc", PublicKey: "ssh-ed25519 AAAAC3Nza flui"}},
	Bootstrap: &contract.Bootstrap{Script: "#!/bin/bash\necho hello\n"},
	Volumes:   []contract.VolumeToCreate{{Role: "shared", Name: "node-1-shared", SizeGb: 20}, {Role: "data", Name: "node-1-data", SizeGb: 10}}}

func TestOVH(t *testing.T) {
	Run(t, Subject{
		Path: build(t, "flui-provider-ovh", hurried), Hidden: 150 * time.Millisecond, Secrets: []string{fakeopenstack.Password},
		New: func(t *testing.T) (World, *protocol.Connection) {
			c, conn := openstackAccount(t)
			return openstackWorld{c}, conn
		},
		Creations: []Creation{
			{Method: "servers.create", Named: true, Things: 3, Params: ovhServer},
			{Method: "networks.create", Named: true, Things: 3, Params: contract.CreateNetworkParams{Name: "net-1", Range: "10.0.0.0/16", Location: "GRA",
				Subnets: []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "GRA"}, {Range: "10.0.2.0/24", Location: "GRA"}}}},
		},
	})
}

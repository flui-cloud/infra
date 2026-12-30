package conformance

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeazure"
	"github.com/flui-cloud/infra/protocol"
)

type azureWorld struct{ *fakeazure.Cloud }

func (w azureWorld) SetFaults(f Faults) {
	w.Cloud.SetFaults(fakeazure.Faults{HangAtWrite: f.HangAtWrite, FailAtWrite: f.FailAtWrite, Hidden: f.Hidden, Ready: 20 * time.Millisecond})
}

// hastyAzure makes the module wait milliseconds where Azure needs seconds.
var hastyAzure = map[string]string{"paceText": "10ms", "settleText": "400ms", "bootingText": "150ms"}

func signedIn() *protocol.Connection {
	return &protocol.Connection{ID: "c1", Secrets: map[string]string{"clientSecret": fakeazure.Secret},
		Settings: map[string]string{"tenant": fakeazure.Tenant, "client": fakeazure.Client, "subscription": fakeazure.Subscription}}
}

func azureAccount(t *testing.T, c *fakeazure.Cloud) *protocol.Connection {
	server := httptest.NewServer(c)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	conn := signedIn()
	conn.Settings["address"] = server.URL
	return conn
}

var (
	azureStanding = contract.Ref{ID: fakeazure.Standing, Location: fakeazure.Region}
	azureNetwork  = contract.CreateNetworkParams{Name: "Net 1", Range: "10.0.0.0/16", Location: "italynorth",
		Subnets: []contract.SubnetParams{{Range: "10.0.1.0/24"}, {Range: "10.0.2.0/24"}}, Labels: contract.Labels{"flui-cluster-id": "c 1/é&=]"}}
	azureFirewall = contract.CreateFirewallParams{Name: "fw-1", Network: &azureStanding, Rules: []contract.Rule{ssh, web, out}}
	azureServer   = contract.CreateServerParams{Name: "Node 1", Machine: "Standard_B2s", Location: "italynorth", Zone: "italynorth-1", Image: contract.Image{OS: "ubuntu", Version: "24.04"},
		SSHKeys: []contract.ServerKey{{Name: "flui-abc", PublicKey: "ssh-ed25519 AAAAC3Nza flui"}}, Labels: contract.Labels{"flui-cluster-id": "c1", "Loud": "YES"},
		Networks: []contract.ServerNetwork{{Ref: azureStanding}}, PublicAddress: contract.FixedAddress, Bootstrap: &contract.Bootstrap{Script: "#!/bin/bash\necho hello\n"},
		Volumes: []contract.VolumeToCreate{{Role: "shared", Name: "node-1-shared", SizeGb: 20}, {Role: "data", Name: "node-1-data", SizeGb: 10}}}
)

func TestAzure(t *testing.T) {
	t.Parallel()
	Run(t, Subject{
		Path: build(t, "flui-provider-azure", hastyAzure), Hidden: 150 * time.Millisecond, Secrets: []string{fakeazure.Secret, "a-token-for-the-tests"},
		New: func(t *testing.T) (World, *protocol.Connection) {
			c := fakeazure.New()
			return azureWorld{c}, azureAccount(t, c)
		},
		Creations: []Creation{
			{Method: "servers.create", Named: true, Things: 5, Params: azureServer, Usable: func(value json.RawMessage) bool {
				var s contract.Server
				return json.Unmarshal(value, &s) == nil && s.Addresses.Public4 != "" && len(s.Volumes) == 2
			}},
			{Method: "networks.create", Named: true, Things: 1, Params: azureNetwork, Usable: func(value json.RawMessage) bool {
				var n contract.Network
				return json.Unmarshal(value, &n) == nil && len(n.Subnets) == 2
			}},
			{Method: "firewalls.create", Named: true, Things: 1, Params: azureFirewall, Usable: func(value json.RawMessage) bool {
				var f contract.Firewall
				return json.Unmarshal(value, &f) == nil && len(f.Rules) == 3
			}},
		},
	})
}

func TestAzureIsAskedOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	path := build(t, "flui-provider-azure", hastyAzure)
	said := func(status int, code string) http.HandlerFunc {
		return saying(status, j, `{"error":{"code":"`+code+`","message":"x"}}`)
	}
	answers := map[string]http.HandlerFunc{"no answer": cut, "too many calls": said(429, "TooManyRequests"), "a failure": said(500, "InternalServerError"),
		"not now": said(503, "ServiceUnavailable"), "something else going on": said(409, "AnotherOperationInProgress"), "a broken gateway": saying(502, "text/html", "<html>")}
	fresh := func() http.Handler { return fakeazure.New() }
	once{method: "connection.check", provider: fresh, chosen: every, connection: signedIn(), answers: answers}.try(t, path)
	// A read on a connection that was open already is sent again by Go itself
	// when it is cut.
	reading := maps.Clone(answers)
	delete(reading, "no answer")
	once{method: "connection.check", provider: fresh, connection: signedIn(), answers: reading, chosen: func(r *http.Request, _ string) bool {
		return strings.HasPrefix(r.URL.Path, "/subscriptions/")
	}}.try(t, path)
	for method, one := range map[string]struct {
		params any
		path   string
	}{"servers.create": {azureServer, "/virtualMachines/"}, "networks.create": {azureNetwork, "/virtualNetworks/"}, "firewalls.create": {azureFirewall, "/networkSecurityGroups/"}} {
		once{method: method, params: one.params, making: true, provider: fresh, connection: signedIn(), answers: answers,
			chosen: func(r *http.Request, _ string) bool {
				return r.Method == http.MethodPut && strings.Contains(r.URL.Path, one.path)
			}}.try(t, path)
	}
}

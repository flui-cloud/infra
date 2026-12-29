package conformance

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakegoogle"
	"github.com/flui-cloud/infra/protocol"
)

type googleWorld struct{ *fakegoogle.Cloud }

func (w googleWorld) SetFaults(f Faults) {
	w.Cloud.SetFaults(fakegoogle.Faults{HangAtWrite: f.HangAtWrite, FailAtWrite: f.FailAtWrite, Hidden: f.Hidden, Ready: 20 * time.Millisecond})
}

// hastyGoogle makes the module wait milliseconds where Google needs seconds.
var hastyGoogle = map[string]string{"paceText": "10ms", "settleText": "400ms"}

func googleAccount(t *testing.T) (*fakegoogle.Cloud, *protocol.Connection) {
	c := fakegoogle.New()
	server := httptest.NewServer(c)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	return c, &protocol.Connection{ID: "c1", Secrets: map[string]string{"serviceAccountKey": c.Key()}, Settings: map[string]string{"address": server.URL}}
}

var (
	standing      = contract.Ref{ID: fakegoogle.New().Standing(), Location: "europe-west4"}
	googleNetwork = contract.CreateNetworkParams{Name: "Net 1", Range: "10.0.0.0/16", Location: "europe-west4",
		Subnets: []contract.SubnetParams{{Range: "10.0.1.0/24"}, {Range: "10.0.2.0/24"}}, Labels: contract.Labels{"flui-cluster-id": "c 1/é]"}}
	googleFirewall = contract.CreateFirewallParams{Name: "fw-1", Network: &standing, Rules: []contract.Rule{ssh, web, out}}
	googleServer   = contract.CreateServerParams{Name: "Node 1", Machine: "e2-medium", Location: "europe-west4", Image: contract.Image{OS: "ubuntu", Version: "24.04"},
		SSHKeys: []contract.ServerKey{{Name: "flui-abc", PublicKey: "ssh-ed25519 AAAAC3Nza flui"}}, Labels: contract.Labels{"flui-cluster-id": "c1", "Loud": "YES"},
		Networks: []contract.ServerNetwork{{Ref: standing}}, PublicAddress: contract.FixedAddress, Bootstrap: &contract.Bootstrap{Script: "#!/bin/bash\necho hello\n"},
		Volumes: []contract.VolumeToCreate{{Role: "shared", Name: "node-1-shared", SizeGb: 20}, {Role: "data", Name: "node-1-data", SizeGb: 10}}}
)

func TestGoogle(t *testing.T) {
	t.Parallel()
	key := fakegoogle.New().Key()
	Run(t, Subject{
		Path: build(t, "flui-provider-google", hastyGoogle), Hidden: 150 * time.Millisecond, Secrets: []string{key, key[len(key)/2 : len(key)/2+40]},
		New: func(t *testing.T) (World, *protocol.Connection) {
			c, conn := googleAccount(t)
			return googleWorld{c}, conn
		},
		Creations: []Creation{
			{Method: "servers.create", Named: true, Things: 4, Params: googleServer, Usable: func(value json.RawMessage) bool {
				var s contract.Server
				return json.Unmarshal(value, &s) == nil && s.Addresses.Public4Survives && len(s.Volumes) == 2
			}},
			{Method: "networks.create", Named: true, Things: 3, Params: googleNetwork},
			{Method: "firewalls.create", Named: true, Things: 1, Params: googleFirewall, Usable: func(value json.RawMessage) bool {
				var f contract.Firewall
				return json.Unmarshal(value, &f) == nil && len(f.Rules) == 3 && len(f.Rules[0].Peers)+len(f.Rules[1].Peers)+len(f.Rules[2].Peers) == 5
			}},
		},
	})
}

func TestGoogleIsAskedOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	path := build(t, "flui-provider-google", hastyGoogle)
	c := &protocol.Connection{ID: "c", Secrets: map[string]string{"serviceAccountKey": fakegoogle.New().Key()}}
	said := func(status int, reason string) http.HandlerFunc {
		return saying(status, j, `{"error":{"code":1,"message":"x","errors":[{"reason":"`+reason+`","message":"x"}]}}`)
	}
	answers := map[string]http.HandlerFunc{"no answer": cut, "too many calls": said(403, "rateLimitExceeded"), "slow down": said(429, "rateLimitExceeded"),
		"a failure": said(503, "backendError"), "a broken gateway": saying(502, "text/html", "<html>")}
	fresh := func() http.Handler { return fakegoogle.New() }
	once{method: "connection.check", provider: fresh, chosen: every, connection: c, answers: answers}.try(t, path)
	plain := googleServer
	plain.Volumes, plain.PublicAddress = nil, ""
	for method, one := range map[string]struct {
		params any
		path   string
	}{"servers.create": {plain, "/zones/europe-west4-a/instances"}, "networks.create": {googleNetwork, "/global/networks"}, "firewalls.create": {googleFirewall, "/global/firewalls"}} {
		once{method: method, params: one.params, making: true, provider: fresh, connection: c, answers: answers,
			chosen: func(r *http.Request, _ string) bool {
				return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, one.path)
			}}.try(t, path)
	}
}

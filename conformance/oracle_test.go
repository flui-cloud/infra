package conformance

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeoracle"
	"github.com/flui-cloud/infra/protocol"
)

type oracleWorld struct{ *fakeoracle.Cloud }

func (w oracleWorld) SetFaults(f Faults) {
	w.Cloud.SetFaults(fakeoracle.Faults{HangAtWrite: f.HangAtWrite, FailAtWrite: f.FailAtWrite, Hidden: f.Hidden, Ready: 20 * time.Millisecond})
}

// hastyOracle makes the module wait milliseconds where Oracle needs seconds.
var hastyOracle = map[string]string{"paceText": "10ms", "settleText": "400ms"}

func opening(c *fakeoracle.Cloud) *protocol.Connection {
	return &protocol.Connection{ID: "c1", Secrets: map[string]string{"privateKey": c.Key()}, Settings: map[string]string{"configuration": c.Configuration()}}
}

func oracleAccount(t *testing.T) (*fakeoracle.Cloud, *protocol.Connection) {
	c := fakeoracle.New()
	server := httptest.NewServer(c)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	conn := opening(c)
	conn.Settings["address"] = server.URL
	return c, conn
}

var (
	oracleStanding = contract.Ref{ID: fakeoracle.New().Standing(), Location: fakeoracle.Region}
	oracleNetwork  = contract.CreateNetworkParams{Name: "Net 1", Range: "10.0.0.0/16", Location: "eu-frankfurt-1",
		Subnets: []contract.SubnetParams{{Range: "10.0.1.0/24"}, {Range: "10.0.2.0/24"}}, Labels: contract.Labels{"flui-cluster-id": "c 1/é&=]"}}
	oracleFirewall = contract.CreateFirewallParams{Name: "fw-1", Network: &oracleStanding, Rules: []contract.Rule{ssh, web, out}}
	oracleServer   = contract.CreateServerParams{Name: "Node 1", Machine: "VM.Standard.E4.Flex-2-4", Location: "eu-frankfurt-1", Image: contract.Image{OS: "ubuntu", Version: "24.04"},
		SSHKeys: []contract.ServerKey{{Name: "flui-abc", PublicKey: "ssh-ed25519 AAAAC3Nza flui"}}, Labels: contract.Labels{"flui-cluster-id": "c1", "Loud": "YES"},
		Networks: []contract.ServerNetwork{{Ref: oracleStanding}}, PublicAddress: contract.FixedAddress, Bootstrap: &contract.Bootstrap{Script: "#!/bin/bash\necho hello\n"},
		Volumes: []contract.VolumeToCreate{{Role: "shared", Name: "node-1-shared", SizeGb: 60}, {Role: "data", Name: "node-1-data", SizeGb: 50}}}
)

func TestOracle(t *testing.T) {
	t.Parallel()
	key := fakeoracle.New().Key()
	Run(t, Subject{
		Path: build(t, "flui-provider-oracle", hastyOracle), Hidden: 150 * time.Millisecond, Secrets: []string{key, key[len(key)/2 : len(key)/2+40]},
		New: func(t *testing.T) (World, *protocol.Connection) {
			c, conn := oracleAccount(t)
			return oracleWorld{c}, conn
		},
		Creations: []Creation{
			{Method: "servers.create", Named: true, Things: 4, Params: oracleServer, Usable: func(value json.RawMessage) bool {
				var s contract.Server
				return json.Unmarshal(value, &s) == nil && s.Addresses.Public4 != "" && len(s.Volumes) == 2
			}},
			{Method: "networks.create", Named: true, Things: 4, Params: oracleNetwork, Usable: func(value json.RawMessage) bool {
				var n contract.Network
				return json.Unmarshal(value, &n) == nil && len(n.Subnets) == 2
			}},
			{Method: "firewalls.create", Named: true, Things: 1, Params: oracleFirewall, Usable: func(value json.RawMessage) bool {
				var f contract.Firewall
				return json.Unmarshal(value, &f) == nil && len(f.Rules) == 2 && len(f.Rules[0].Peers)+len(f.Rules[1].Peers) == 3
			}},
		},
	})
}

func TestOracleIsAskedOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	path := build(t, "flui-provider-oracle", hastyOracle)
	c := opening(fakeoracle.New())
	said := func(status int, code string) http.HandlerFunc {
		return saying(status, j, `{"code":"`+code+`","message":"x"}`)
	}
	answers := map[string]http.HandlerFunc{"no answer": cut, "too many calls": said(429, "TooManyRequests"), "a failure": said(500, "InternalServerError"),
		"not now": said(503, "ServiceUnavailable"), "something else going on": said(409, "Conflict"), "a broken gateway": saying(502, "text/html", "<html>")}
	fresh := func() http.Handler { return fakeoracle.New() }
	once{method: "connection.check", provider: fresh, chosen: every, connection: c, answers: answers}.try(t, path)
	for method, one := range map[string]struct {
		params any
		path   string
	}{"servers.create": {oracleServer, "/instances"}, "networks.create": {oracleNetwork, "/vcns"}, "firewalls.create": {oracleFirewall, "/networkSecurityGroups"}} {
		once{method: method, params: one.params, making: true, provider: fresh, connection: c, answers: answers,
			chosen: func(r *http.Request, _ string) bool {
				return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, one.path)
			}}.try(t, path)
	}
}

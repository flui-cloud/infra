package conformance

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeproxmox"
	"github.com/flui-cloud/infra/protocol"
)

type proxmoxWorld struct{ *fakeproxmox.Cloud }

func (w proxmoxWorld) SetFaults(f Faults) {
	w.Cloud.SetFaults(fakeproxmox.Faults{HangAtWrite: f.HangAtWrite, FailAtWrite: f.FailAtWrite, Hidden: f.Hidden, Ready: 20 * time.Millisecond})
}

// hastyProxmox makes the module wait milliseconds where Proxmox needs seconds.
var hastyProxmox = map[string]string{"paceText": "10ms", "settleText": "400ms", "bootingText": "1s"}

var quickProxmox = fakeproxmox.Faults{Ready: 20 * time.Millisecond}

func withToken() *protocol.Connection {
	return &protocol.Connection{ID: "c1", Secrets: map[string]string{"token": fakeproxmox.Secret}, Settings: map[string]string{"tokenId": fakeproxmox.TokenID}}
}

func proxmoxAccount(t *testing.T, c *fakeproxmox.Cloud) *protocol.Connection {
	server := httptest.NewServer(c)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	conn := withToken()
	conn.Settings["address"] = server.URL
	return conn
}

func proxmoxServer(name, ip string) contract.CreateServerParams {
	return contract.CreateServerParams{Name: name, Machine: "2c-4g", Location: fakeproxmox.Node, Image: contract.Image{OS: "ubuntu", Version: "24.04"},
		SSHKeys: []contract.ServerKey{{Name: "flui-abc", PublicKey: "ssh-ed25519 AAAAC3Nza+/= flui@one"}, {Name: "two", PublicKey: "ssh-rsa AAAAB3 two\n"}}, Labels: contract.Labels{"flui-cluster-id": "c 1/é&=]", "Loud": "YES"},
		Networks: []contract.ServerNetwork{{Address: &contract.AssignedAddress{IP: ip, Prefix: 24, Gateway: "10.0.0.1", DNS: []string{"1.1.1.1", "9.9.9.9"}}}},
		Volumes:  []contract.VolumeToCreate{{Role: "shared", Name: "node-1-shared", SizeGb: 20, Labels: contract.Labels{"flui-cluster-id": "c1"}}, {Role: "data", Name: "node-1-data", SizeGb: 10}}}
}

func TestProxmox(t *testing.T) {
	t.Parallel()
	Run(t, Subject{
		Path: build(t, "flui-provider-proxmox", hastyProxmox), Hidden: 150 * time.Millisecond, Secrets: []string{fakeproxmox.Secret},
		New: func(t *testing.T) (World, *protocol.Connection) {
			c := fakeproxmox.New()
			return proxmoxWorld{c}, proxmoxAccount(t, c)
		},
		Creations: []Creation{
			{Method: "servers.create", Things: 1, Params: proxmoxServer("Node 1", "10.0.0.11"), Usable: func(value json.RawMessage) bool {
				var s contract.Server
				return json.Unmarshal(value, &s) == nil && s.Status == contract.ServerRunning && len(s.Volumes) == 2 && len(s.Addresses.Private) == 1
			}},
		},
	})
}

func TestProxmoxIsAskedOnce(t *testing.T) {
	t.Parallel()
	const j = "application/json"
	path := build(t, "flui-provider-proxmox", hastyProxmox)
	answers := map[string]http.HandlerFunc{"no answer": cut, "a failure": saying(500, j, `{"data":null}`), "a computer that does not answer": saying(595, j, `{"data":null}`),
		"a broken gateway": saying(502, "text/html", "<html>"), "another page": saying(200, "text/html", "<html>")}
	fresh := func() http.Handler { return fakeproxmox.New() }
	once{method: "connection.check", provider: fresh, chosen: every, connection: withToken(), answers: answers}.try(t, path)
	for _, last := range []string{"/download-url", "/qemu", "/config", "/resize", "/status/start"} {
		t.Run(last, func(t *testing.T) {
			once{method: "servers.create", params: proxmoxServer("one", "10.0.0.11"), making: true, provider: fresh, connection: withToken(), answers: answers,
				chosen: func(r *http.Request, _ string) bool {
					return r.Method != http.MethodGet && strings.HasSuffix(r.URL.Path, last)
				}}.try(t, path)
		})
	}
}

type proxmoxCase struct{ bench[*fakeproxmox.Cloud] }

// onProxmox gives a test an account of its own, on a module that waits little.
func onProxmox(t *testing.T) func(name string, f func(t *testing.T, c *proxmoxCase)) {
	path := build(t, "flui-provider-proxmox", hastyProxmox)
	return func(name string, f func(t *testing.T, c *proxmoxCase)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cloud := fakeproxmox.New()
			cloud.SetFaults(quickProxmox)
			c := &proxmoxCase{bench[*fakeproxmox.Cloud]{t: t, cloud: cloud}}
			c.Path, c.world, c.connection = path, proxmoxWorld{cloud}, proxmoxAccount(t, cloud)
			c.p = c.start(t)
			f(t, c)
		})
	}
}

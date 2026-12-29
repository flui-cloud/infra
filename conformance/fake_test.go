package conformance

import (
	"encoding/json"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakecloud"
	"github.com/flui-cloud/infra/protocol"
)

type fakeWorld struct{ cloud *fakecloud.Cloud }

func (w *fakeWorld) SetFaults(f Faults) {
	w.cloud.SetFaults(fakecloud.Faults{HangAtWrite: f.HangAtWrite, FailAtWrite: f.FailAtWrite,
		VisibleAfterMs: int(f.Hidden.Milliseconds()), ReadyAfterMs: 20})
}
func (w *fakeWorld) Writes() int { return w.cloud.Writes() }
func (w *fakeWorld) Things() []string {
	out := []string{}
	for _, o := range w.cloud.Objects("") {
		out = append(out, o.ID+" "+o.Labels[contract.LabelRole])
	}
	return out
}

func build(t *testing.T, name string, pace map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	flags := ""
	for k, v := range pace {
		flags += " -X github.com/flui-cloud/infra/providers/" + strings.TrimPrefix(name, "flui-provider-") + "." + k + "=" + v
	}
	if out, err := exec.Command("go", "build", "-ldflags", flags, "-o", path, "../cmd/"+name).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return path
}

func TestFake(t *testing.T) {
	Run(t, Subject{
		Path: build(t, "flui-provider-fake", nil), Hidden: 150 * time.Millisecond, Secrets: []string{fakecloud.Token},
		New: func(t *testing.T) (World, *protocol.Connection) {
			w := &fakeWorld{cloud: fakecloud.New()}
			server := httptest.NewServer(w.cloud)
			t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
			return w, &protocol.Connection{ID: "c1", Secrets: map[string]string{"token": fakecloud.Token}, Settings: map[string]string{"endpoint": server.URL}}
		},
		Creations: []Creation{
			{Method: "servers.create", Named: true, Things: 3, Params: contract.CreateServerParams{Name: "node-1", Machine: "small", Location: "nowhere-1",
				Image:   contract.Image{OS: "ubuntu", Version: "24.04"},
				Volumes: []contract.VolumeToCreate{{Role: "shared", Name: "node-1-shared", SizeGb: 20}, {Role: "data", Name: "node-1-data", SizeGb: 10}}}},
			{Method: "networks.create", Named: true, Things: 2, Params: contract.CreateNetworkParams{Name: "net-1", Range: "10.0.0.0/16", Location: "nowhere-1",
				Subnets: []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "nowhere-1"}}}},
			{Method: "firewalls.create", Named: true, Things: 1, Params: contract.CreateFirewallParams{Name: "fw-1", Rules: []contract.Rule{{Direction: "in", Protocol: "tcp", Port: "443", Peers: []string{"0.0.0.0/0"}}}}},
			{Method: "objectStorage.issueKey", Things: 1, Usable: func(v json.RawMessage) bool {
				var k contract.IssuedKey
				return json.Unmarshal(v, &k) == nil && k.SecretKey != ""
			}, Params: contract.IssueKeyParams{Bucket: "backups", Location: "nowhere-1", Name: "k"}},
		},
	})
}

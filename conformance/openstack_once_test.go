package conformance

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/protocol"
)

// TestOpenStackIsAskedOnce loses or refuses every call that makes something.
// Nothing may send it again on its own: first the module has to look.
func TestOpenStackIsAskedOnce(t *testing.T) {
	path := build(t, "flui-provider-openstack", swift)
	const j = "application/json"
	answers := map[string]http.HandlerFunc{"no answer": cut, "too many calls": saying(429, j, `{"overLimit":{"code":429,"message":"rate"}}`),
		"a broken gateway": saying(502, "text/html", "<html>"), "a full service": saying(503, j, `{"error":{"message":"busy"}}`)}
	for _, one := range []struct {
		method string
		params any
		last   string
	}{
		{"networks.create", genericNetwork, "/networks"}, {"networks.create", genericNetwork, "/security-groups"}, {"networks.create", genericNetwork, "/security-group-rules"},
		{"networks.create", genericNetwork, "/subnets"}, {"networks.create", genericNetwork, "/routers"}, {"networks.create", genericNetwork, "/add_router_interface"},
		{"servers.create", genericServer, "/os-keypairs"}, {"servers.create", genericServer, "/servers"}, {"servers.create", genericServer, "/floatingips"},
		{"servers.create", genericServer, "/volumes"}, {"servers.create", genericServer, "/os-volume_attachments"}, {"servers.create", fromVolume(), "/volumes"},
	} {
		for name, answer := range answers {
			t.Run(one.method+one.last+" "+name, func(t *testing.T) {
				t.Parallel()
				cloud := fakeopenstack.Generic(fakeopenstack.Options{})
				p := &refusing{provider: cloud, answer: answer, chosen: func(r *http.Request, _ string) bool {
					return r.Method != http.MethodGet && strings.HasSuffix(r.URL.Path, one.last)
				}}
				s := httptest.NewServer(p)
				t.Cleanup(s.Close)
				m, err := Start(path)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(m.Kill)
				c := &protocol.Connection{ID: "c1", Secrets: map[string]string{"credentials": fmt.Sprintf(appFile, s.URL)}}
				r := NewRecord(one.method, home, "k", one.params)
				for range 30 {
					if _, err = r.Advance(m, c, 10e9); err != nil || p.seen.Load() > 0 {
						break
					}
				}
				if p.seen.Load() != 1 || err == nil {
					t.Fatalf("asked %d times: %v", p.seen.Load(), err)
				}
			})
		}
	}
}

// TestOpenStackMissesNothing loses the answer to a call that was carried out,
// for the calls that leave nothing with a mark on it.
func TestOpenStackMissesNothing(t *testing.T) {
	path := build(t, "flui-provider-openstack", swift)
	for _, last := range []string{"/add_router_interface", "/security-group-rules", "/tags", "/os-volume_attachments"} {
		t.Run(strings.Trim(last, "/"), func(t *testing.T) {
			t.Parallel()
			o := fakeopenstack.Options{Lacks: []string{"standard-attr-description"}}
			c := &openstackCase{bench[*fakeopenstack.Cloud]{t: t}}
			c.Path, c.cloud = path, fakeopenstack.Generic(o)
			lost := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet || !strings.HasSuffix(r.URL.Path, last) || lost > 0 {
					c.cloud.ServeHTTP(w, r)
					return
				}
				lost++
				c.cloud.ServeHTTP(httptest.NewRecorder(), r)
				cut(w, r)
			}))
			t.Cleanup(s.Close)
			c.connection = &protocol.Connection{ID: "c1", Secrets: map[string]string{"credentials": fmt.Sprintf(appFile, s.URL)}}
			c.p = c.start(t)
			var net contract.Network
			c.must("networks.create", genericNetwork, &net)
			p := genericServer
			p.Networks = []contract.ServerNetwork{{Ref: net.Ref}}
			c.answers(c.server(p))
			if lost != 1 {
				t.Fatalf("lost %d answers", lost)
			}
			c.left(9)
			for _, g := range c.cloud.Bodies("security-groups") {
				if rules := g["security_group_rules"].([]fakeopenstack.M); g["name"] != "default" && len(rules) != 4 {
					t.Errorf("%v", g)
				}
			}
			if !slices.ContainsFunc(c.cloud.Bodies("floatingips"), func(b fakeopenstack.M) bool { return b["tags"] != nil }) {
				t.Error("the address has no mark")
			}
		})
	}
}

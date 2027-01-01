package conformance

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/protocol"
)

// mute is a cloud that keeps no description, and does not say when an address
// was made either.
var mute = []string{"standard-attr-description", "standard-attr-timestamp"}

// between is a cloud with something in front of it that sees every call first.
func between(t *testing.T, path string, o fakeopenstack.Options, front func(c *openstackCase, w http.ResponseWriter, r *http.Request)) *openstackCase {
	c := &openstackCase{bench[*fakeopenstack.Cloud]{t: t}}
	c.Path, c.cloud = path, fakeopenstack.Generic(o)
	c.cloud.SetFaults(quick)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { front(c, w, r) }))
	t.Cleanup(s.Close)
	c.connection = &protocol.Connection{ID: "c1", Secrets: map[string]string{"credentials": fmt.Sprintf(appFile, s.URL)}, Settings: map[string]string{}}
	c.p = c.start(t)
	return c
}

// TestOpenStackGivesBackALostAddress loses the answer that says an address was
// made, and Flui never asks again: it goes straight to cleaning up.
func TestOpenStackGivesBackALostAddress(t *testing.T) {
	path := build(t, "flui-provider-openstack", swift)
	for name, lacks := range map[string][]string{"described": nil, "not described": mute[:1], "not described, without a date": mute} {
		for _, way := range []string{"servers.delete", "resources.delete"} {
			t.Run(name+" "+way, func(t *testing.T) {
				t.Parallel()
				var once sync.Once
				c := between(t, path, fakeopenstack.Options{Lacks: lacks}, func(c *openstackCase, w http.ResponseWriter, r *http.Request) {
					lost := false
					if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/floatingips") {
						once.Do(func() { lost = true })
					}
					if !lost {
						c.cloud.ServeHTTP(w, r)
						return
					}
					c.cloud.ServeHTTP(httptest.NewRecorder(), r)
					cut(w, r)
				})
				r := NewRecord("servers.create", home, "k", noDisks("node-1"))
				var err error
				for range 60 {
					var o *Outcome
					if o, err = r.Advance(c.p, c.connection, 10e9); err != nil {
						break
					}
					time.Sleep(time.Duration(o.RetryAfterMs) * time.Millisecond)
				}
				if err == nil || len(c.cloud.Bodies("floatingips")) != 1 {
					t.Fatalf("%v with %d addresses", err, len(c.cloud.Bodies("floatingips")))
				}
				var found contract.FindResult
				c.told("resources.find", contract.FindParams{Installation: home, Key: "k"}, &found)
				if len(found.Resources) != 2 || found.Resources[1].Type != contract.TypeAddress || found.Resources[1].Key != "k" {
					t.Fatalf("%+v", found.Resources)
				}
				if way == "servers.delete" {
					c.must(way, contract.RefParams{Ref: found.Resources[0].Ref}, nil)
				} else {
					c.must(way, contract.DeleteResourcesParams{Resources: found.Resources}, nil)
				}
				c.left(0)
			})
		}
	}
}

// TestOpenStackTakesNoAddress has a person give a server an address while it is
// still being made.
func TestOpenStackTakesNoAddress(t *testing.T) {
	path := build(t, "flui-provider-openstack", swift)
	for name, lacks := range map[string][]string{"described": nil, "not described": mute[:1]} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var once sync.Once
			c := between(t, path, fakeopenstack.Options{Lacks: lacks}, func(c *openstackCase, w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/floatingips") {
					ports := c.cloud.Bodies("ports")
					if i := slices.IndexFunc(ports, func(p fakeopenstack.M) bool { return strings.HasPrefix(fmt.Sprint(p["device_owner"]), "compute:") }); i >= 0 {
						once.Do(func() {
							c.cloud.Put("floatingips", "RegionOne", "", fakeopenstack.M{"port_id": ports[i]["id"], "floating_ip_address": "203.0.113.77", "floating_network_id": fakeOuter, "description": "", "tags": []string{"mail"}})
						})
					}
				}
				c.cloud.ServeHTTP(w, r)
			})
			c.fails(protocol.Conflict, "Somebody gave the address 203.0.113.77", "servers.create", noDisks("node-1"))
			if all := c.cloud.Bodies("floatingips"); len(all) != 1 || fmt.Sprint(all[0]["tags"]) != "[mail]" {
				t.Errorf("%v", all)
			}
		})
	}
}

func TestOpenStackOwners(t *testing.T) {
	groupless := shared()
	groupless.OpenDefault = true
	tryAll(t, []scene{
		{"the networks of other projects", fakeopenstack.Options{}, func(c *openstackCase) {
			c.cloud.Put("networks", "RegionOne", "net-1", fakeopenstack.M{"router:external": false, "shared": false, "tenant_id": "another", "project_id": "another"})
			c.network()
			var list contract.NetworksResult
			c.told("networks.list", struct{}{}, &list)
			if len(list.Networks) != 2 {
				c.t.Errorf("%+v", list.Networks)
			}
		}},
		{"a cloud that keeps deleted servers", fakeopenstack.Options{Keeps: true}, func(c *openstackCase) {
			net := c.network()
			p := fromVolume()
			p.Volumes, p.Networks = nil, []contract.ServerNetwork{{Ref: net.Ref}}
			c.must("servers.delete", contract.RefParams{Ref: c.server(p).Ref}, nil)
			c.left(5)
			made := c.must("servers.create", p, nil)
			c.must("resources.delete", contract.DeleteResourcesParams{Resources: made.Resources}, nil)
			c.must("networks.delete", contract.RefParams{Ref: net.Ref}, nil)
			c.left(0)
		}},
		{"two networks, one without a group", groupless, func(c *openstackCase) {
			net := c.network()
			groups := c.cloud.Bodies("security-groups")
			c.cloud.Forget("security-groups", groups[len(groups)-1]["id"].(string))
			p := noDisks("node-1")
			p.Networks = []contract.ServerNetwork{{Ref: net.Ref}, p.Networks[0]}
			if o := c.server(p); !c.cloud.Reachable(o.ID, 443) || len(o.Addresses.Private) != 2 {
				c.t.Errorf("%+v", o.Addresses)
			}
		}},
	})
}

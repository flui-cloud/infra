// Package fakeopenstack is an OpenStack cloud that exists only in memory. It
// refuses what a real one refuses, and fails on demand.
package fakeopenstack

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

const (
	Username = "user-fake"
	Password = "fake-password-0123456789"
	Project  = "0a1b2c3d4e5f"
	pageSize = 2
)

// Regions are the ones the account can use.
var Regions = []string{"GRA11", "SBG5", "EU-WEST-PAR"}

type Faults struct {
	HangAtWrite, FailAtWrite int
	Hidden, Ready            time.Duration
	// NoRoom leaves a new server in error.
	NoRoom bool
	// Console is what a server prints, by how many restarts it has had. The
	// last one stays.
	Console []string
	// Silent makes the console unreadable.
	Silent bool
	// DropTokens refuses every token given out so far.
	DropTokens bool
}

const healthy = "cloud-init running 'init-local' at\ncloud-init running 'init' at\nCloud-init finished at now. Datasource DataSourceOpenStackLocal"

type M = map[string]any

type thing struct {
	kind, region, id string
	made             time.Time
	body             M
	// standing is there from the start, and hidden is never listed.
	standing, hidden bool
}

type Cloud struct {
	mu      sync.Mutex
	things  []*thing
	faults  Faults
	writes  int
	next    int
	token   int
	keys    []M
	Actions []string
	mux     *http.ServeMux
	generic *Options
	// Domains are only at OVHcloud.
	Domains *Domains
}

func New() *Cloud {
	c := &Cloud{mux: http.NewServeMux(), token: 1}
	for _, r := range Regions {
		c.add("networks", r, "Ext-Net", M{"router:external": true, "shared": true, "tags": []string{}})
	}
	c.mux.HandleFunc("POST /v3/auth/tokens", c.signIn)
	c.mux.HandleFunc("GET /v3/auth/projects", c.guard(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, 200, M{"projects": []M{{"id": Project, "name": "flui tests", "enabled": true}, {"id": "off", "name": "old", "enabled": false}}})
	}))
	c.mux.HandleFunc("GET /v3/users/{user}/credentials/OS-EC2", c.guard(func(w http.ResponseWriter, _ *http.Request) { answer(w, 200, M{"credentials": c.keys}) }))
	c.write("POST /v3/users/{user}/credentials/OS-EC2", func(r *http.Request, in M) (int, any) {
		k := M{"access": "access-1", "secret": "storage-secret-1", "tenant_id": in["tenant_id"]}
		c.keys = append(c.keys, k)
		return 201, M{"credential": k}
	})
	const compute, network, volume, image = "/{region}/compute", "/{region}/network/v2.0", "/{region}/volume", "/{region}/image/v2"
	c.read(compute+"/limits", func(*http.Request) (int, any) {
		return 200, M{"limits": M{"absolute": M{"maxTotalCores": 20, "totalCoresUsed": 4, "maxTotalInstances": 10, "totalInstancesUsed": 2}}}
	})
	c.read(compute+"/flavors/detail", func(*http.Request) (int, any) {
		return 200, M{"flavors": []M{{"id": "f-1", "name": "d2-4", "vcpus": 2, "ram": 4000, "disk": 50}, {"id": "f-2", "name": "zz9-8", "vcpus": 4, "ram": 8000, "disk": 50},
			{"id": "f-3", "name": "a100-180", "vcpus": 15, "ram": 180000, "disk": 300}, {"id": "f-5", "name": "x9-8", "vcpus": 4, "ram": 8000, "disk": 50},
			{"id": "f-6", "name": "b300-1920", "vcpus": 240, "ram": 1920000, "disk": 400}, {"id": "f-4", "name": "win-d2-4", "vcpus": 2, "ram": 4000, "disk": 50}}}
	})
	c.read(image+"/images", func(*http.Request) (int, any) {
		return 200, M{"images": []M{{"id": "i-old", "name": "Ubuntu 24.04", "created_at": "2026-01-01T00:00:00Z"}, {"id": "i-new", "name": "Ubuntu 24.04", "created_at": "2026-06-01T00:00:00Z"},
			{"id": "i-uefi", "name": "Ubuntu 24.04 - UEFI", "created_at": "2026-07-01T00:00:00Z"}, {"id": "i-debian", "name": "Debian 12", "created_at": "2026-06-01T00:00:00Z"}}}
	})
	c.compute(compute)
	c.network(network)
	c.volumes(volume)
	c.domains()
	return c
}

func (c *Cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) { c.mux.ServeHTTP(w, r) }

func (c *Cloud) SetFaults(f Faults) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults, c.writes = f, 0
	if f.DropTokens {
		c.token++
	}
}

func (c *Cloud) Writes() int { c.mu.Lock(); defer c.mu.Unlock(); return c.writes }

// Things names what the account holds, shown or not.
func (c *Cloud) Things() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []string{}
	for _, t := range c.things {
		if c.generic != nil && !c.counted(t) {
			continue
		}
		if c.generic != nil || t.kind != "ports" && t.kind != "keypairs" && t.body["name"] != "Ext-Net" {
			out = append(out, fmt.Sprintf("%s %s %v", t.kind, t.id, t.body["name"]))
		}
	}
	return out
}

// Bodies are the things of a kind as they were asked for.
func (c *Cloud) Bodies(kind string) []M {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []M{}
	for _, t := range c.things {
		if t.kind == kind {
			out = append(out, t.body)
		}
	}
	return out
}

func (c *Cloud) add(kind, region, name string, body M) *thing {
	c.next++
	t := &thing{kind: kind, region: region, id: fmt.Sprintf("%s-%d", kind, c.next), made: time.Now(), body: body}
	body["id"], body["name"] = t.id, name
	c.things = append(c.things, t)
	return t
}

func (c *Cloud) shown(t *thing) bool {
	return t.standing || t.kind == "keypairs" || t.body["name"] == "Ext-Net" || time.Since(t.made) >= c.faults.Hidden
}
func (c *Cloud) ready(t *thing) bool { return time.Since(t.made) >= c.faults.Ready }

func (c *Cloud) all(kind, region string) []*thing {
	out := []*thing{}
	for _, t := range c.things {
		if t.kind == kind && t.region == region && c.shown(t) {
			out = append(out, t)
		}
	}
	return out
}

func (c *Cloud) find(kind string, r *http.Request, name string) *thing {
	for _, t := range c.all(kind, r.PathValue("region")) {
		if t.id == r.PathValue(name) {
			return t
		}
	}
	return nil
}

func (c *Cloud) drop(t *thing) {
	c.things = slices.DeleteFunc(c.things, func(o *thing) bool { return o == t })
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func refuse(status int, message string) (int, any) {
	return status, M{"conflictingRequest": M{"code": status, "message": message}}
}

var notFound = M{"itemNotFound": M{"code": 404, "message": "not found"}}

func (c *Cloud) signIn(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Auth struct {
			Identity struct {
				Password struct {
					User struct{ Name, Password string }
				}
			}
			Scope *struct{}
		}
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	if u := in.Auth.Identity.Password.User; u.Name != Username || u.Password != Password {
		answer(w, 401, M{"error": M{"code": 401, "message": "The request you have made requires authentication."}})
		return
	}
	c.mu.Lock()
	w.Header().Set("X-Subject-Token", fmt.Sprintf("token-%d", c.token))
	c.mu.Unlock()
	catalog := []M{}
	if in.Auth.Scope != nil {
		for kind, path := range map[string]string{"compute": "compute", "network": "network", "volumev3": "volume", "image": "image"} {
			ends := []M{}
			for _, region := range Regions {
				ends = append(ends, M{"interface": "internal", "region": region, "url": "http://127.0.0.1:1"},
					M{"interface": "public", "region_id": region, "url": "http://" + r.Host + "/" + region + "/" + path + "/"})
			}
			catalog = append(catalog, M{"type": kind, "endpoints": ends})
		}
	}
	answer(w, 201, M{"token": M{"expires_at": time.Now().Add(time.Hour), "catalog": catalog, "user": M{"id": "u-1"}}})
}

func (c *Cloud) guard(f http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		good := r.Header.Get("X-Auth-Token") == fmt.Sprintf("token-%d", c.token)
		c.mu.Unlock()
		if !good {
			answer(w, 401, M{"error": M{"code": 401, "message": "expired"}})
			return
		}
		f(w, r)
	}
}

func (c *Cloud) read(path string, f func(r *http.Request) (int, any)) {
	c.mux.HandleFunc("GET "+path, c.guard(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		status, body := f(r)
		c.mu.Unlock()
		answer(w, status, body)
	}))
}

// write counts a change that went through, and may lose its answer.
func (c *Cloud) write(pattern string, f func(r *http.Request, in M) (int, any)) {
	c.mux.HandleFunc(pattern, c.guard(func(w http.ResponseWriter, r *http.Request) {
		var in M
		_ = json.NewDecoder(r.Body).Decode(&in)
		c.mu.Lock()
		status, body := f(r, in)
		hang, fail := false, false
		_, asks := in["os-getConsoleOutput"]
		if _, screen := in["remote_console"]; status < 300 && !asks && !screen {
			c.writes++
			hang, fail = c.writes == c.faults.HangAtWrite, c.writes == c.faults.FailAtWrite
		}
		c.mu.Unlock()
		switch {
		case hang:
			<-r.Context().Done()
		case fail:
			answer(w, 503, nil)
		default:
			answer(w, status, body)
		}
	}))
}

// pages answers a list a few at a time. The link names a host nobody outside
// can reach, as real clouds do.
func (c *Cloud) pages(path, kind string, view func(*thing) M) {
	c.read(path, func(r *http.Request) (int, any) {
		return c.page(r, kind, c.all(kind, r.PathValue("region")), view)
	})
}

func (c *Cloud) page(r *http.Request, kind string, all []*thing, view func(*thing) M) (int, any) {
	from, _ := strconv.Atoi(r.URL.Query().Get("marker"))
	to := min(from+pageSize, len(all))
	list := []M{}
	for _, t := range all[from:to] {
		list = append(list, view(t))
	}
	out := M{kind: list}
	if to < len(all) {
		out[kind+"_links"] = []M{{"rel": "next", "href": fmt.Sprintf("http://inside.invalid/x?marker=%d", to)}}
	}
	return 200, out
}

func (c *Cloud) one(path, kind, name string, view func(*thing) M) {
	c.read(path+"/{id}", func(r *http.Request) (int, any) {
		if t := c.find(kind, r, "id"); t != nil {
			return 200, M{name: view(t)}
		}
		return 404, notFound
	})
}

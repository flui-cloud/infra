// Package fakecloud is a provider that does not exist: an HTTP service with
// delays and failures on demand, to try a module against.
package fakecloud

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Token is the one credential the service accepts.
const Token = "fake-token-0123456789"

// Faults change how the service behaves.
type Faults struct {
	// VisibleAfterMs hides a new object from reads for a while.
	VisibleAfterMs int `json:"visibleAfterMs"`
	// ReadyAfterMs keeps a new object "building".
	ReadyAfterMs int `json:"readyAfterMs"`
	// HangAtWrite does the nth write and never answers it.
	HangAtWrite int `json:"hangAtWrite"`
	// FailAtWrite does the nth write and answers 503.
	FailAtWrite int `json:"failAtWrite"`
	// NoRoomFor refuses a machine for lack of space.
	NoRoomFor string `json:"noRoomFor"`
}

// Object is anything the service holds.
type Object struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind"`
	Name      string            `json:"name"`
	Status    string            `json:"status"`
	Labels    map[string]string `json:"labels"`
	Props     map[string]any    `json:"props"`
	CreatedAt time.Time         `json:"createdAt"`
}

type Cloud struct {
	mu      sync.Mutex
	objects map[string]*Object
	faults  Faults
	writes  int
	next    int
	mux     *http.ServeMux
}

func New() *Cloud {
	c := &Cloud{objects: map[string]*Object{}, mux: http.NewServeMux()}
	c.mux.HandleFunc("POST /_faults", c.setFaults)
	c.mux.HandleFunc("GET /_state", c.state)
	c.mux.HandleFunc("GET /v1/account", c.auth(func(w http.ResponseWriter, _ *http.Request) {
		answer(w, 200, map[string]string{"id": "acct-1", "name": "fake account"})
	}))
	c.mux.HandleFunc("GET /v1/{kind}", c.auth(c.list))
	c.mux.HandleFunc("POST /v1/{kind}", c.auth(c.create))
	c.mux.HandleFunc("GET /v1/{kind}/{id}", c.auth(c.get))
	c.mux.HandleFunc("PATCH /v1/{kind}/{id}", c.auth(c.patch))
	c.mux.HandleFunc("DELETE /v1/{kind}/{id}", c.auth(c.remove))
	return c
}

func (c *Cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) { c.mux.ServeHTTP(w, r) }

// SetFaults replaces the faults and starts counting writes again.
func (c *Cloud) SetFaults(f Faults) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults, c.writes = f, 0
}

// Objects returns everything of a kind, visible or not.
func (c *Cloud) Objects(kind string) []Object {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []Object{}
	for _, o := range c.objects {
		if kind == "" || o.Kind == kind {
			out = append(out, *o)
		}
	}
	slices.SortFunc(out, func(a, b Object) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Writes counts the writes since the faults were last set.
func (c *Cloud) Writes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writes
}

func (c *Cloud) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+Token {
			answer(w, 401, map[string]string{"code": "bad_token", "message": "token refused: " + r.Header.Get("Authorization")})
			return
		}
		h(w, r)
	}
}

func (c *Cloud) setFaults(w http.ResponseWriter, r *http.Request) {
	var f Faults
	if json.NewDecoder(r.Body).Decode(&f) != nil {
		w.WriteHeader(400)
		return
	}
	c.SetFaults(f)
	answer(w, 200, map[string]bool{"ok": true})
}

func (c *Cloud) state(w http.ResponseWriter, _ *http.Request) {
	answer(w, 200, map[string]any{"objects": c.Objects(""), "writes": c.Writes()})
}

func (c *Cloud) visible(o *Object) bool {
	return time.Since(o.CreatedAt) >= time.Duration(c.faults.VisibleAfterMs)*time.Millisecond
}

func (c *Cloud) shown(o *Object) Object {
	out := *o
	out.Labels, out.Props = maps.Clone(o.Labels), maps.Clone(o.Props)
	if out.Status == "building" && time.Since(o.CreatedAt) >= time.Duration(c.faults.ReadyAfterMs)*time.Millisecond {
		out.Status = "active"
	}
	return out
}

func (c *Cloud) list(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []Object{}
	for _, o := range c.objects {
		if o.Kind == r.PathValue("kind") && c.visible(o) {
			out = append(out, c.shown(o))
		}
	}
	slices.SortFunc(out, func(a, b Object) int { return strings.Compare(a.ID, b.ID) })
	answer(w, 200, out)
}

func (c *Cloud) find(r *http.Request) *Object {
	o := c.objects[r.PathValue("id")]
	if o == nil || o.Kind != r.PathValue("kind") || !c.visible(o) {
		return nil
	}
	return o
}

func (c *Cloud) get(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if o := c.find(r); o != nil {
		answer(w, 200, c.shown(o))
		return
	}
	missing(w)
}

func (c *Cloud) create(w http.ResponseWriter, r *http.Request) {
	var o Object
	if json.NewDecoder(r.Body).Decode(&o) != nil {
		w.WriteHeader(400)
		return
	}
	c.mu.Lock()
	if m, _ := o.Props["machine"].(string); m != "" && m == c.faults.NoRoomFor {
		c.mu.Unlock()
		answer(w, 409, map[string]string{"code": "no_room", "message": "no host available"})
		return
	}
	c.next++
	o.Kind, o.CreatedAt, o.Status = r.PathValue("kind"), time.Now(), "building"
	o.ID = fmt.Sprintf("%s-%04d", o.Kind, c.next)
	if o.Props == nil {
		o.Props = map[string]any{}
	}
	if o.Kind == "servers" {
		o.Props["publicIp"] = fmt.Sprintf("203.0.113.%d", c.next%250+1)
	}
	c.objects[o.ID] = &o
	shown := c.shown(&o)
	if o.Kind == "access" {
		shown.Props["secret"] = fmt.Sprintf("shown-once-%04d", c.next)
	}
	c.finish(w, r, 201, shown)
}

func (c *Cloud) patch(w http.ResponseWriter, r *http.Request) {
	var change Object
	if json.NewDecoder(r.Body).Decode(&change) != nil {
		w.WriteHeader(400)
		return
	}
	c.mu.Lock()
	o := c.find(r)
	if o == nil {
		c.mu.Unlock()
		missing(w)
		return
	}
	if change.Status != "" {
		o.Status = change.Status
	}
	maps.Copy(o.Props, change.Props)
	c.finish(w, r, 200, c.shown(o))
}

func (c *Cloud) remove(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	o := c.find(r)
	if o == nil {
		c.mu.Unlock()
		missing(w)
		return
	}
	for _, other := range c.objects {
		if other.Kind != "servers" && other.Props["server"] == o.ID || other.Props["network"] == o.ID {
			c.mu.Unlock()
			answer(w, 409, map[string]string{"code": "in_use", "message": other.ID + " still uses it"})
			return
		}
	}
	delete(c.objects, o.ID)
	c.finish(w, r, 200, map[string]bool{"ok": true})
}

// finish releases the lock and answers a write that has already happened.
func (c *Cloud) finish(w http.ResponseWriter, r *http.Request, status int, body any) {
	c.writes++
	hang, fail := c.writes == c.faults.HangAtWrite, c.writes == c.faults.FailAtWrite
	c.mu.Unlock()
	switch {
	case hang:
		<-r.Context().Done()
	case fail:
		answer(w, 503, map[string]string{"code": "busy", "message": "try again"})
	default:
		answer(w, status, body)
	}
}

func missing(w http.ResponseWriter) {
	answer(w, 404, map[string]string{"code": "missing", "message": "no such object"})
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

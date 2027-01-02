// Package fakevultr simulates the parts of Vultr the module uses. Like the
// real one it takes any number of things with the same name, enforces no
// firewall without rules, deletes what is in use without a word, and drops
// the tags of a server changed without sending them again.
package fakevultr

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	Token        = "FAKEVULTRKEY0123456789"
	Organization = "0f0f0f0f-0000-4000-8000-000000000001"
	// page is small so that following a list is always tried.
	page     = 2
	maxRules = 50
)

type M = map[string]any

type Faults struct {
	HangAtWrite, FailAtWrite int
	Hidden, Ready            time.Duration
	// Refused is answered to the next changes of a path, one after the other.
	Refused map[string][]string
}

type thing struct {
	kind, id string
	made     time.Time
	f        M
	rules    []M
}

type Cloud struct {
	mu     sync.Mutex
	things []*thing
	faults Faults
	writes int
	next   int
	// Calls are the changes asked for, in order, and Bodies what they carried.
	Calls  []string
	Bodies []M
	// Blocked answers as Vultr does to an address that is not allowed.
	Blocked bool
	// ACL are the permissions of the key's user.
	ACL []string
	mux *http.ServeMux
}

func New() *Cloud {
	c := &Cloud{ACL: []string{"subscriptions", "subscriptions_view", "provisioning", "firewall"}, mux: http.NewServeMux()}
	c.reading()
	c.changing()
	c.domains()
	return c
}

func (c *Cloud) SetFaults(f Faults) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults, c.writes = f, 0
}

func (c *Cloud) Writes() int { c.mu.Lock(); defer c.mu.Unlock(); return c.writes }

// Things names what costs or stays, shown or not. Keys are shared by servers.
func (c *Cloud) Things() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []string{}
	for _, t := range c.things {
		if t.kind != "ssh-keys" && t.kind != "records" {
			out = append(out, t.kind+" "+t.id)
		}
	}
	return out
}

// Asked is how many times a change went through, by method and first word.
func (c *Cloud) Asked(call string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, one := range c.Calls {
		if one == call {
			n++
		}
	}
	return n
}

// Body is what the last such change carried.
func (c *Cloud) Body(call string) M {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.Calls) - 1; i >= 0; i-- {
		if c.Calls[i] == call {
			return c.Bodies[i]
		}
	}
	return nil
}

// Rules are the ones a firewall holds.
func (c *Cloud) Rules(id string) []M {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.things {
		if t.id == id {
			return slices.Clone(t.rules)
		}
	}
	return nil
}

// Add puts something there that Flui did not make.
func (c *Cloud) Add(kind string, f M) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.add(kind, f).id
}

func (c *Cloud) add(kind string, f M) *thing {
	c.next++
	t := &thing{kind: kind, id: fmt.Sprintf("%08x-0000-4000-8000-%012x", c.next, c.next), made: time.Now(), f: f}
	c.things = append(c.things, t)
	return t
}

func (c *Cloud) shown(t *thing) bool { return time.Since(t.made) >= c.faults.Hidden }
func (c *Cloud) ready(t *thing) bool { return time.Since(t.made) >= c.faults.Ready }

func (c *Cloud) find(kind, id string) *thing {
	for _, t := range c.things {
		if t.kind == kind && t.id == id && c.shown(t) {
			return t
		}
	}
	return nil
}

func (c *Cloud) all(kind string) []*thing {
	out := []*thing{}
	for _, t := range c.things {
		if t.kind == kind && c.shown(t) {
			out = append(out, t)
		}
	}
	return out
}

func (c *Cloud) drop(t *thing) {
	c.things = slices.DeleteFunc(c.things, func(o *thing) bool { return o == t })
}

func text(v any) string { s, _ := v.(string); return s }

func number(v any) int { n, _ := v.(float64); return int(n) }

func answer(w http.ResponseWriter, status int, body any) {
	if body == nil {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func fail(w http.ResponseWriter, status int, message string) {
	answer(w, status, M{"error": message, "status": status})
}

var aUUID = regexp.MustCompile(`^[0-9a-f-]{36}$`)

func (c *Cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if c.Blocked {
		fail(w, 401, "Unauthorized IP address: 203.0.113.9")
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+Token {
		fail(w, 401, "Invalid API token.")
		return
	}
	// Vultr takes an id that is not one for another address.
	if parts := strings.Split(r.URL.Path, "/"); len(parts) > 3 && !named(parts[2]) && !aUUID.MatchString(parts[3]) {
		fail(w, 405, "Method not allowed. Must be one of: PATCH")
		return
	}
	c.mux.ServeHTTP(w, r)
}

// change does a write under the lock and answers it, unless a fault is due.
// name is what it is called in Calls.
func (c *Cloud) change(pattern, name string, do func(r *http.Request, body M) (int, any)) {
	c.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		body := M{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		c.mu.Lock()
		if waiting := c.faults.Refused[name]; len(waiting) > 0 {
			c.faults.Refused[name] = waiting[1:]
			c.mu.Unlock()
			fail(w, 400, waiting[0])
			return
		}
		status, out := do(r, body)
		if status >= 400 {
			c.mu.Unlock()
			fail(w, status, text(out))
			return
		}
		c.Calls, c.Bodies = append(c.Calls, name), append(c.Bodies, body)
		c.writes++
		hang, broken := c.writes == c.faults.HangAtWrite, c.writes == c.faults.FailAtWrite
		c.mu.Unlock()
		switch {
		case hang:
			<-r.Context().Done()
		case broken:
			answer(w, 503, M{"error": "Service unavailable", "status": 503})
		default:
			answer(w, status, out)
		}
	})
}

// list answers a page at a time.
func (c *Cloud) list(pattern, key string, all func(r *http.Request) ([]any, bool)) {
	c.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		found, there := all(r)
		c.mu.Unlock()
		if !there {
			fail(w, 404, "Not found.")
			return
		}
		cursor := r.URL.Query().Get("cursor")
		from, _ := strconv.Atoi(strings.TrimPrefix(cursor, "from-"))
		// The next record is named by its id, so one deleted meanwhile moves nothing.
		if after, by := strings.CutPrefix(cursor, "next__"); by {
			for from = 0; from < len(found) && text(found[from].(M)["id"]) < after; from++ {
			}
		}
		to, next := min(from+page, len(found)), ""
		if to < len(found) {
			if next = "from-" + strconv.Itoa(to); key == "records" {
				next = "next__" + text(found[to].(M)["id"])
			}
		}
		answer(w, 200, M{key: found[from:to], "meta": M{"total": len(found), "links": M{"next": next, "prev": ""}}})
	})
}

func (c *Cloud) one(pattern, kind, key string, view func(*thing) M) {
	c.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if t := c.find(kind, r.PathValue("id")); t != nil {
			answer(w, 200, M{key: view(t)})
			return
		}
		fail(w, 404, "Not found.")
	})
}

// Package fakegoogle simulates the parts of Compute Engine, Cloud DNS and Cloud
// Billing the module uses. Like the real one it accepts almost every change at once
// and finishes it later, sometimes with an error, keeps each name to one thing
// only, and refuses to delete what something else still uses.
package fakegoogle

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	Project       = "flui-test-1234"
	ProjectNumber = 440055006600
	Email         = "flui@" + Project + ".iam.gserviceaccount.com"
	front         = "https://www.googleapis.com/compute/v1/projects/" + Project + "/"
	// page is small so that following a list is always tried.
	page     = 2
	standing = "standing"
)

type M = map[string]any

// Failure is what Google says of a change it does not make.
type Failure struct {
	Status          int
	Reason, Message string
}

type Faults struct {
	HangAtWrite, FailAtWrite int
	Hidden, Ready            time.Duration
	// Refused is answered at once to the next changes with a name, and Late
	// comes at the end of the work Google had accepted.
	Refused, Late map[string][]Failure
	// Off is a service nobody turned on.
	Off []string
	// Unreached is a zone that does not answer.
	Unreached string
	// Denied is the permission the key does not have on domains.
	Denied string
}

type thing struct {
	kind, name, where string
	id                uint64
	made              time.Time
	f                 M
}

type job struct {
	name, where string
	target      uint64
	made        time.Time
	failure     *Failure
}

type Cloud struct {
	mu     sync.Mutex
	things []*thing
	sets   []recordSet
	jobs   []job
	faults Faults
	writes int
	next   uint64
	key    *rsa.PrivateKey
	// Calls are the changes asked for, in order, and Bodies what they carried.
	Calls  []string
	Bodies []M
	mux    *http.ServeMux
}

var shared = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

func New() *Cloud {
	c := &Cloud{key: shared(), next: 1000, sets: firstRecords(), mux: http.NewServeMux()}
	c.add("networks", "default", "global", M{"autoCreateSubnetworks": true})
	n := c.add("networks", standing, "global", M{"description": standing + " [flui flui-place=europe-west4]"})
	c.add("subnetworks", standing, "regions/europe-west4", M{"description": standing + " [flui flui-place=europe-west4-a]", "network": n.link(), "ipCidrRange": "10.9.0.0/16"})
	for _, t := range c.things {
		t.made = time.Time{}
	}
	c.reading()
	c.changing()
	c.domains()
	return c
}

// Standing is a network that is there from the start.
func (c *Cloud) Standing() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strconv.FormatUint(c.named("networks", "global", standing).id, 10)
}

// Key is the file of a service account that may do everything here.
func (c *Cloud) Key() string {
	der, _ := x509.MarshalPKCS8PrivateKey(c.key)
	out, _ := json.Marshal(M{"type": "service_account", "project_id": Project, "private_key_id": "k1", "client_email": Email,
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "token_uri": "https://oauth2.example.invalid/token"})
	return string(out)
}

func (c *Cloud) SetFaults(f Faults) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults, c.writes = f, 0
}

func (c *Cloud) Writes() int { c.mu.Lock(); defer c.mu.Unlock(); return c.writes }

// Things names what costs or stays, shown or not. The rules of a firewall and
// the first disk of a server come with them, as long as they are there.
func (c *Cloud) Things() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []string{}
	for _, t := range c.things {
		switch {
		case t.name == "default", t.name == standing:
			continue
		case t.kind == "disks" && t.f["sourceImage"] != nil && len(c.users(t)) > 0:
			continue
		case t.kind == "firewalls" && t.f["disabled"] != true && c.named("firewalls", "global", text(list(t.f["targetTags"])[0])) != nil:
			continue
		}
		out = append(out, t.kind+" "+t.name)
	}
	return out
}

// Asked is how many times a change went through.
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

// Add puts something there that Flui did not make.
func (c *Cloud) Add(kind, name, where string, f M) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strconv.FormatUint(c.add(kind, name, where, f).id, 10)
}

// Edit changes something the way a person would in the console.
func (c *Cloud) Edit(kind string, match func(name string, f M) bool, change func(f M)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.things {
		if t.kind == kind && match(t.name, t.f) {
			change(t.f)
		}
	}
}

func (c *Cloud) add(kind, name, where string, f M) *thing {
	c.next++
	t := &thing{kind: kind, name: name, where: where, id: c.next, made: time.Now(), f: f}
	c.things = append(c.things, t)
	return t
}

func (c *Cloud) shown(t *thing) bool { return time.Since(t.made) >= c.faults.Hidden }
func (c *Cloud) ready(t *thing) bool {
	return time.Since(t.made) >= max(c.faults.Ready, c.faults.Hidden)
}

// named finds something whether it is shown or not.
func (c *Cloud) named(kind, where, name string) *thing {
	for _, t := range c.things {
		if t.kind == kind && t.where == where && (t.name == name || strconv.FormatUint(t.id, 10) == name) {
			return t
		}
	}
	return nil
}

func (c *Cloud) find(kind, where, name string) *thing {
	if t := c.named(kind, where, name); t != nil && c.shown(t) {
		return t
	}
	return nil
}

func (c *Cloud) drop(t *thing) {
	c.things = slices.DeleteFunc(c.things, func(o *thing) bool { return o == t })
}

func (t *thing) link() string { return front + t.where + "/" + t.kind + "/" + t.name }

// linked finds what a link names.
func (c *Cloud) linked(link any) *thing {
	_, after, _ := strings.Cut(text(link), "projects/"+Project+"/")
	parts := strings.Split(after, "/")
	if len(parts) < 3 {
		return nil
	}
	return c.named(parts[len(parts)-2], strings.Join(parts[:len(parts)-2], "/"), parts[len(parts)-1])
}

func text(v any) string    { s, _ := v.(string); return s }
func list(v any) []any     { l, _ := v.([]any); return l }
func fields(v any) M       { m, _ := v.(M); return m }
func last(s string) string { return s[strings.LastIndexByte(s, '/')+1:] }

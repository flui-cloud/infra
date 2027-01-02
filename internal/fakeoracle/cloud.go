// Package fakeoracle simulates the parts of Oracle Cloud the module uses. Like
// the real one it takes everything through a few states before it is ready,
// goes on listing what was deleted, answers "not found" to who may not look,
// and remembers what was asked with a token.
package fakeoracle

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	Region  = "eu-frankfurt-1"
	Second  = "eu-milan-1"
	Tenancy = "ocid1.tenancy.oc1..aaaatestflui"
	User    = "ocid1.user.oc1..aaaauserflui"
	// page is small so that following a list is always tried.
	page     = 2
	standing = "standing"
	prefix   = "Uocm:"
)

type M = map[string]any

// Failure is what Oracle says of a change it does not make.
type Failure struct {
	Status        int
	Code, Message string
}

type Faults struct {
	HangAtWrite, FailAtWrite int
	Hidden, Ready            time.Duration
	// Refused is answered to the next changes with a name.
	Refused map[string][]Failure
	// Full are the zones without room for a server, and TakenBack how many
	// servers go away while they are being made.
	Full      []string
	TakenBack int
	// Blind is a user without a policy, NoRegions one that may not list the
	// regions, and NoDeleting one that may not delete.
	// NoRoom is one that may not ask what there is a place for.
	Blind, NoRegions, NoDeleting, NoRoom bool
	NoPrices                             bool
}

type thing struct {
	kind, region, id string
	made             time.Time
	f                M
	// then is the state it goes to by itself, and after what happens there.
	then  string
	since time.Time
	after func()
}

type asked struct {
	body string
	made *thing
}

type Cloud struct {
	mu     sync.Mutex
	things []*thing
	sets   []recordSet
	tokens map[string]asked
	faults Faults
	writes int
	next   int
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
	c := &Cloud{key: shared(), next: 1000, sets: firstRecords(), mux: http.NewServeMux(), tokens: map[string]asked{}}
	for _, region := range []string{Region, Second} {
		n := c.network(region, M{"displayName": standing, "cidrBlocks": []any{"10.9.0.0/16"}})
		c.add("subnet", region, "AVAILABLE", M{"displayName": standing, "vcnId": n.id, "cidrBlock": "10.9.0.0/16", "virtualRouterIp": "10.9.0.1", "securityListIds": []any{n.f["defaultSecurityListId"]}})
	}
	for _, t := range c.things {
		t.made = time.Time{}
		if t.kind == "securitylist" {
			t.f["ingressSecurityRules"] = []any{}
		}
	}
	c.reading()
	c.networks()
	c.firewalls()
	c.addresses()
	c.volumes()
	c.servers()
	c.domains()
	return c
}

// Standing is a network that is there from the start.
func (c *Cloud) Standing() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := slices.IndexFunc(c.things, func(t *thing) bool { return t.kind == "vcn" && t.region == Region && t.f["displayName"] == standing })
	return c.things[at].id
}

// Key opens this account, along with Configuration.
func (c *Cloud) Key() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(c.key)}))
}

func (c *Cloud) print() string {
	public, _ := x509.MarshalPKIXPublicKey(&c.key.PublicKey)
	parts := []string{}
	for _, b := range md5.Sum(public) {
		parts = append(parts, fmt.Sprintf("%02x", b))
	}
	return strings.Join(parts, ":")
}

// Configuration is the text the console shows for the key.
func (c *Cloud) Configuration() string {
	return "[DEFAULT]\nuser=" + User + "\nfingerprint=" + c.print() + "\ntenancy=" + Tenancy + "\nregion=" + Region + "\nkey_file=<path to your private keyfile> # TODO\n"
}

func (c *Cloud) SetFaults(f Faults) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults, c.writes = f, 0
}

func (c *Cloud) Writes() int { c.mu.Lock(); defer c.mu.Unlock(); return c.writes }

var counted = []string{"vcn", "subnet", "internetgateway", "networksecuritygroup", "instance", "volume", "publicip"}

// Things names what costs or stays, shown or not. An ordinary address comes
// and goes with its server.
func (c *Cloud) Things() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tick()
	out := []string{}
	for _, t := range c.things {
		if t.gone() || !slices.Contains(counted, t.kind) || t.f["displayName"] == standing || t.f["lifetime"] == "EPHEMERAL" {
			continue
		}
		out = append(out, t.kind+" "+text(t.f["displayName"]))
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
	if at := slices.Index(c.Calls, call); at >= 0 {
		for i := len(c.Calls) - 1; i >= at; i-- {
			if c.Calls[i] == call {
				return c.Bodies[i]
			}
		}
	}
	return nil
}

// Edit changes something the way a person would in the console.
func (c *Cloud) Edit(kind string, change func(id string, f M)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.things {
		if t.kind == kind && !t.gone() {
			change(t.id, t.f)
		}
	}
}

// Lose takes a server away the way Oracle does by itself.
func (c *Cloud) Lose(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t := c.get("instance", id); t != nil {
		t.turn("TERMINATED", "", nil)
		c.away(t)
	}
}

func (c *Cloud) add(kind, region, state string, f M) *thing {
	c.next++
	where := region
	if kind == "tenancy" {
		where = ""
	}
	t := &thing{kind: kind, region: region, id: fmt.Sprintf("ocid1.%s.oc1.%s.aaaa%08d", kind, where, c.next), made: time.Now(), f: f}
	f["id"], f["compartmentId"], f["lifecycleState"], f["timeCreated"] = t.id, Tenancy, state, t.made.UTC().Format(time.RFC3339Nano)
	c.things = append(c.things, t)
	return t
}

// turn puts a thing in a state it leaves by itself.
func (t *thing) turn(now, then string, after func()) {
	t.f["lifecycleState"], t.then, t.since, t.after = now, then, time.Now(), after
}

func (t *thing) state() string { return text(t.f["lifecycleState"]) }

func (t *thing) gone() bool { return t.state() == "TERMINATED" || t.state() == "DETACHED" }

// tick moves on everything whose time has come.
func (c *Cloud) tick() {
	for _, t := range slices.Clone(c.things) {
		if t.then == "" || time.Since(t.since) < c.faults.Ready {
			continue
		}
		after := t.after
		t.f["lifecycleState"], t.then, t.after = t.then, "", nil
		if after != nil {
			after()
		}
	}
}

func (c *Cloud) shown(t *thing) bool { return time.Since(t.made) >= c.faults.Hidden }

// get finds something whether it is shown or not, unless it is gone.
func (c *Cloud) get(kind, id string) *thing {
	for _, t := range c.things {
		if t.kind == kind && t.id == id && !t.gone() {
			return t
		}
	}
	return nil
}

// where are the things of a kind that have a value in a field.
func (c *Cloud) where(kind, field string, value any) []*thing {
	out := []*thing{}
	for _, t := range c.things {
		if t.kind == kind && !t.gone() && t.f[field] == value {
			out = append(out, t)
		}
	}
	return out
}

func (c *Cloud) forget(t *thing) {
	c.things = slices.DeleteFunc(c.things, func(o *thing) bool { return o == t })
}

func text(v any) string { s, _ := v.(string); return s }
func list(v any) []any  { l, _ := v.([]any); return l }
func fields(v any) M    { m, _ := v.(M); return m }
func number(v any) int  { n, _ := v.(float64); return int(n) }

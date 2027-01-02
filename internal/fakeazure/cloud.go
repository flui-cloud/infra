// Package fakeazure simulates the parts of Azure Resource Manager the module
// uses. Like the real one it accepts almost every change at once and finishes
// it later, sometimes with an error, keeps a name to one thing only and changes
// that when it is asked for again, and refuses to delete what is in use.
package fakeazure

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	Tenant       = "11111111-aaaa-4bbb-8ccc-000000000001"
	Client       = "22222222-aaaa-4bbb-8ccc-000000000002"
	Subscription = "33333333-aaaa-4bbb-8ccc-000000000003"
	Secret       = "s3c~ret.OfTheApplication_0123456789abcd"
	Region       = "italynorth"
	Second       = "westeurope"
	group        = "flui"
	standing     = "standing"
	// page is small so that following a list is always tried.
	page = 2

	networks  = "microsoft.network/virtualnetworks"
	cards     = "microsoft.network/networkinterfaces"
	addresses = "microsoft.network/publicipaddresses"
	walls     = "microsoft.network/networksecuritygroups"
	disks     = "microsoft.compute/disks"
	servers   = "microsoft.compute/virtualmachines"
)

// written is how Azure itself writes the kinds.
var written = map[string]string{networks: "Microsoft.Network/virtualNetworks", cards: "Microsoft.Network/networkInterfaces", addresses: "Microsoft.Network/publicIPAddresses",
	walls: "Microsoft.Network/networkSecurityGroups", disks: "Microsoft.Compute/disks", servers: "Microsoft.Compute/virtualMachines"}

type M = map[string]any

// Failure is what Azure says of a change it does not make.
type Failure struct {
	Status        int
	Code, Message string
}

type Faults struct {
	HangAtWrite, FailAtWrite int
	Hidden, Ready            time.Duration
	// Refused is answered at once to the next changes with a name, and Late is
	// what becomes of the next servers that were accepted.
	Refused map[string][]Failure
	Late    []Failure
	// Broken are the next changes to a kind of thing of the network that are
	// accepted and then not made. Azure shows them all the same.
	Broken map[string]int
	// Forbidden are the calls this application has no right to.
	Forbidden []string
	NoPrices  bool
	// PricesBusy is how many questions the price list refuses first.
	PricesBusy int
	// May are the processors allowed of the kind of a machine, or of every kind
	// under "cores". Without a number there is room.
	May map[string]int
	// Boots is how long a system does not hear what is asked of it.
	Boots time.Duration
	// Trial is a subscription of the free trial, and Off one that is over.
	Trial, Off bool
}

type thing struct {
	kind, name string
	made       time.Time
	f          M
	// then is what it becomes by itself, and since when.
	then  func()
	since time.Time
}

type Cloud struct {
	mu     sync.Mutex
	things []*thing
	sets   []*recordSet
	// on are the services turned on, and there says the resource group is.
	on     map[string]time.Time
	there  bool
	faults Faults
	writes int
	next   int
	// Calls are the changes asked for, in order, and Bodies what they carried.
	Calls  []string
	Bodies []M
	// Missed is how many requests a system could not hear.
	Missed int
}

// New is a subscription with a resource group and a network in it.
func New() *Cloud {
	c := &Cloud{next: 10, there: true, sets: firstRecords(), on: map[string]time.Time{"microsoft.compute": {}, "microsoft.network": {}}}
	n := c.add(networks, standing, M{"location": Region, "tags": M{"flui-id": "0000feed"}, "properties": M{"provisioningState": "Succeeded", "addressSpace": M{"addressPrefixes": []any{"10.9.0.0/16"}}}})
	n.f["properties"].(M)["subnets"] = []any{c.subnet(n, M{"name": "one", "properties": M{"addressPrefix": "10.9.0.0/16"}})}
	n.made = time.Time{}
	return c
}

// Empty is a subscription nobody used yet.
func Empty() *Cloud { return &Cloud{next: 10, on: map[string]time.Time{}} }

// Standing is the network that is there from the start.
const Standing = standing + ":0000feed"

func (c *Cloud) SetFaults(f Faults) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults, c.writes = f, 0
}

func (c *Cloud) Writes() int { c.mu.Lock(); defer c.mu.Unlock(); return c.writes }

// Things names what costs or stays, shown or not. The first disk of a server
// comes with it, as long as it is there.
func (c *Cloud) Things() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tick()
	out := []string{}
	for _, t := range c.things {
		if t.name == standing || t.kind == disks && t.p()["osType"] != nil && c.named(servers, last(text(t.f["managedBy"]))) != nil {
			continue
		}
		out = append(out, last(written[t.kind])+" "+t.name)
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
func (c *Cloud) Add(kind, name string, f M) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.add(strings.ToLower(kind), name, f)
}

// Edit changes something the way a person would in the portal.
func (c *Cloud) Edit(kind, name string, change func(f M)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t := c.named(strings.ToLower(kind), name); t != nil {
		change(t.f)
	}
}

// Lose takes a server away and leaves its parts.
func (c *Cloud) Lose(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t := c.named(servers, name); t != nil {
		c.away(t, false)
	}
}

func (c *Cloud) add(kind, name string, f M) *thing {
	t := &thing{kind: kind, name: name, made: time.Now(), f: f}
	f["name"], f["id"], f["type"] = name, link(kind, name), written[kind]
	c.things = append(c.things, t)
	return t
}

func link(kind, name string) string {
	return fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/%s/%s", Subscription, group, written[kind], name)
}

func (t *thing) p() M { return fields(t.f["properties"]) }

func (t *thing) state() string { return text(t.p()["provisioningState"]) }

// turn puts a thing in a state it leaves by itself.
func (t *thing) turn(state string, then func()) {
	t.p()["provisioningState"], t.since = state, time.Now()
	t.then = func() {
		t.p()["provisioningState"] = "Succeeded"
		if then != nil {
			then()
		}
	}
}

// tick moves on everything whose time has come.
func (c *Cloud) tick() {
	for _, t := range slices.Clone(c.things) {
		if t.then != nil && time.Since(t.since) >= c.faults.Ready {
			then := t.then
			t.then = nil
			then()
		}
	}
}

func (c *Cloud) shown(t *thing) bool { return time.Since(t.made) >= c.faults.Hidden }

// named finds something whether it is shown or not.
func (c *Cloud) named(kind, name string) *thing {
	for _, t := range c.things {
		if t.kind == kind && strings.EqualFold(t.name, name) {
			return t
		}
	}
	return nil
}

// linked finds what a link names.
func (c *Cloud) linked(kind string, ref any) *thing {
	id := strings.ToLower(text(fields(ref)["id"]))
	if _, name, found := strings.Cut(id, "/providers/"+kind+"/"); found {
		return c.named(kind, name)
	}
	return nil
}

func (c *Cloud) drop(t *thing) {
	c.things = slices.DeleteFunc(c.things, func(o *thing) bool { return o == t })
}

func text(v any) string    { s, _ := v.(string); return s }
func list(v any) []any     { l, _ := v.([]any); return l }
func fields(v any) M       { m, _ := v.(M); return m }
func number(v any) int     { n, _ := v.(float64); return int(n) }
func last(s string) string { return s[strings.LastIndexByte(s, '/')+1:] }

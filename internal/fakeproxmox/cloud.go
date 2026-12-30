// Package fakeproxmox is a Proxmox VE of two computers, in memory.
package fakeproxmox

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	TokenID = "flui@pve!flui"
	Secret  = "5f1c9a52-7f0e-4c0b-9d1a-0a1b2c3d4e5f"
	// Node and Other are its computers. Standing is a server Flui did not make.
	Node     = "pve1"
	Other    = "pve2"
	Standing = 100
)

type M = map[string]any

// Failure is what Proxmox says of a change it does not make.
type Failure struct {
	Status  int
	Message string
}

type Faults struct {
	HangAtWrite, FailAtWrite int
	// Hidden is how long a new server is not in the lists, and Ready how long
	// a task takes.
	Hidden, Ready time.Duration
	// Refused is answered at once to the next changes with a name, and Broken is
	// how the next tasks of a sort end.
	Refused map[string][]Failure
	Broken  map[string][]string
	// Half is how many disks a broken task makes before it stops.
	Half int
	// Moving is a server that is on the other computer by the time it is read.
	Moving int
	// Lacking are the rights the token does not have.
	Lacking []string
	// Release is the version, when it is not a recent one.
	Release string
	// Off is a computer that is not on.
	Off string
	// NoImport is a Proxmox as it is after its installation, and More one with
	// more storages than the usual.
	NoImport, More bool
	// Boots is how long a system does not hear that it has to shut down.
	Boots time.Duration
}

type machine struct {
	vmid   int
	node   string
	config M
	// pending are the changes a task made and could not finish.
	pending M
	on      bool
	started time.Time
	made    time.Time
	// lock is what is being done to it.
	lock string
}

type task struct {
	upid, sort, node, exit string
	vmid                   int
	until                  time.Time
	// then is what it does once it is over.
	then func()
}

type Cloud struct {
	mu       sync.Mutex
	schema   schema
	machines []*machine
	tasks    []*task
	// images are the files kept to import, by computer.
	images map[string][]string
	faults Faults
	writes int
	next   int
	// Calls are the changes asked for, in order, and Bodies what they carried.
	Calls  []string
	Bodies []M
}

// New is a Proxmox with one server that is not Flui's.
func New() *Cloud {
	c := &Cloud{schema: described(), images: map[string][]string{}, next: 1}
	c.machines = []*machine{{vmid: Standing, node: Node, on: true, started: time.Now().Add(-time.Hour), config: M{"name": "somebody-else", "memory": "2048", "cores": 2, "digest": "0", "scsi0": "local-lvm:vm-100-disk-0,size=10G"}}}
	return c
}

func (c *Cloud) SetFaults(f Faults) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults, c.writes = f, 0
}

func (c *Cloud) Writes() int { c.mu.Lock(); defer c.mu.Unlock(); return c.writes }

// Things names the servers but the one that was there. An image stays for the
// next server, and is not one of them.
func (c *Cloud) Things() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tick()
	out := []string{}
	for _, m := range c.machines {
		if m.vmid != Standing {
			out = append(out, "server "+strconv.Itoa(m.vmid))
		}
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

// Edit changes a server the way a person would.
func (c *Cloud) Edit(vmid int, change func(config M)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.machine(vmid); m != nil {
		change(m.config)
		m.touched()
	}
}

// Move has a server go on on the other computer.
func (c *Cloud) Move(vmid int, node string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.machine(vmid); m != nil {
		m.node = node
	}
}

// Again puts a server that is not Flui's under the number of one that went.
func (c *Cloud) Again(vmid int, config M) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.machines = slices.DeleteFunc(c.machines, func(m *machine) bool { return m.vmid == vmid })
	config["digest"] = "0"
	c.machines = append(c.machines, &machine{vmid: vmid, node: Node, config: config, made: time.Now()})
}

// Lock says that something is going on with a server, or no longer.
func (c *Cloud) Lock(vmid int, lock string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.machine(vmid); m != nil {
		m.lock = lock
	}
}

// Copy clones a server, with its notes and its tags.
func (c *Cloud) Copy(from, to int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.machine(from); m != nil {
		c.machines = append(c.machines, &machine{vmid: to, node: m.node, config: maps.Clone(m.config), made: time.Now()})
	}
}

func (c *Cloud) machine(vmid int) *machine {
	for _, m := range c.machines {
		if m.vmid == vmid {
			return m
		}
	}
	return nil
}

func (m *machine) touched() {
	n, _ := strconv.Atoi(fmt.Sprint(m.config["digest"]))
	m.config["digest"] = strconv.Itoa(n + 1)
}

// begin starts a task and answers its name. One that is to go wrong does
// nothing.
func (c *Cloud) begin(sort, node string, vmid int, then func()) string {
	c.next++
	t := &task{sort: sort, node: node, vmid: vmid, exit: "OK", until: time.Now().Add(c.faults.Ready), then: then,
		upid: fmt.Sprintf("UPID:%s:%08X:%08X:%08X:%s:%d:%s:", node, c.next, c.next, time.Now().Unix(), sort, vmid, TokenID)}
	if waiting := c.faults.Broken[sort]; len(waiting) > 0 {
		c.faults.Broken[sort], t.exit, t.then = waiting[1:], waiting[0], func() {
			if sort == "qmconfig" && then != nil {
				then()
			}
			if m := c.machine(vmid); m != nil && sort == "qmcreate" {
				c.machines = slices.DeleteFunc(c.machines, func(o *machine) bool { return o == m })
			}
		}
	}
	c.tasks = append(c.tasks, t)
	return t.upid
}

// tick ends the tasks whose time has come.
func (c *Cloud) tick() {
	for _, t := range c.tasks {
		if t.then != nil && !time.Now().Before(t.until) {
			then := t.then
			t.then = nil
			then()
		}
	}
}

func (c *Cloud) busy(vmid int) bool {
	return slices.ContainsFunc(c.tasks, func(t *task) bool { return t.vmid == vmid && t.then != nil })
}

func (c *Cloud) shown(m *machine) bool { return time.Since(m.made) >= c.faults.Hidden }

func text(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// size reads "20G", and answers gigabytes.
func size(of string) int {
	_, after, _ := strings.Cut(of, "size=")
	n, _ := strconv.Atoi(strings.TrimRight(strings.Split(after, ",")[0], "GM"))
	if strings.HasPrefix(after, strconv.Itoa(n)+"M") {
		return n / 1024
	}
	return n
}

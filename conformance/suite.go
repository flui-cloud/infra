package conformance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// Faults a simulated provider must be able to show.
type Faults struct {
	HangAtWrite, FailAtWrite int
	Hidden                   time.Duration
}

// World is the simulated provider behind the module.
type World interface {
	SetFaults(Faults)
	// Writes counts the changes made since the faults were set.
	Writes() int
	// Things names everything in the account, whether it shows it or not.
	Things() []string
}

// Subject is a module under test.
type Subject struct {
	Path string
	// New opens an empty account of its own, so cases can run side by side.
	New func(t *testing.T) (World, *protocol.Connection)
	// Secrets are values that must never be written out.
	Secrets []string
	// Creations are the operations that make something.
	Creations []Creation
	// ReadOnly is a module that makes nothing yet.
	ReadOnly bool
	// Hidden is how long this provider may hide a new resource.
	Hidden time.Duration

	world      World
	connection *protocol.Connection
}

// fresh gives a case an account of its own.
func (s Subject) fresh(t *testing.T) Subject {
	t.Helper()
	s.world, s.connection = s.New(t)
	return s
}

// Creation is one operation that makes something.
type Creation struct {
	Method string
	Params any
	// Things is how many the account holds once it is done.
	Things int
	// Named says the provider shows the name, so another thing can hold it.
	Named bool
	// Usable checks the result, when finding the resource again is not enough.
	Usable func(value json.RawMessage) bool
}

const (
	home     = "installation-a"
	neighbor = "installation-b"
)

// Run tries everything the contract promises.
func Run(t *testing.T, s Subject) {
	try := func(t *testing.T, name string, f func(Subject, *testing.T)) {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(s.fresh(t), t) })
	}
	try(t, "descriptor", Subject.descriptor)
	try(t, "ends when its input closes", Subject.ends)
	try(t, "secrets stay inside", Subject.secrets)
	try(t, "many calls at once", Subject.atOnce)
	for _, c := range s.Creations {
		t.Run(c.Method, func(t *testing.T) {
			t.Parallel()
			writes := s.fresh(t).plain(t, c)
			for n := 1; n <= writes; n++ {
				try(t, fmt.Sprintf("module lost after change %d", n), func(s Subject, t *testing.T) { s.broken(t, c, Faults{HangAtWrite: n}, true) })
				try(t, fmt.Sprintf("module lost after change %d, slow to show", n), func(s Subject, t *testing.T) {
					s.broken(t, c, Faults{HangAtWrite: n, Hidden: s.Hidden}, true)
				})
				try(t, fmt.Sprintf("error after change %d", n), func(s Subject, t *testing.T) {
					s.broken(t, c, Faults{FailAtWrite: n, Hidden: s.Hidden}, false)
				})
				try(t, fmt.Sprintf("abandoned after change %d", n), func(s Subject, t *testing.T) { s.abandoned(t, c, n) })
			}
			try(t, "again from the start", func(s Subject, t *testing.T) { s.again(t, c) })
			try(t, "cleaned at once, slow to show", func(s Subject, t *testing.T) { s.hasty(t, c) })
			try(t, "two installations", func(s Subject, t *testing.T) { s.neighbors(t, c) })
			if c.Named {
				try(t, "name already taken", func(s Subject, t *testing.T) { s.taken(t, c) })
			}
			if c.Method == "servers.create" {
				try(t, "two deleted together", func(s Subject, t *testing.T) { s.together(t, c) })
			}
			try(t, "newer bookmark", func(s Subject, t *testing.T) { s.newer(t, c) })
		})
	}
}

func (s Subject) start(t *testing.T) *Process {
	t.Helper()
	p, err := Start(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Kill)
	return p
}

// finish drives an operation to its end.
func (s Subject) finish(t *testing.T, p *Process, r *Record) *Outcome {
	t.Helper()
	for range 2000 {
		o, err := r.Advance(p, s.connection, 20*time.Second)
		if err != nil {
			var known *protocol.Error
			if errors.As(err, &known) && known.Retryable && r.Operation.Attempt < 20 {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			t.Fatal(err)
		}
		if o.State != contract.Running {
			return o
		}
		time.Sleep(time.Duration(o.RetryAfterMs) * time.Millisecond)
	}
	t.Fatal("the operation never ended")
	return nil
}

func (s Subject) descriptor(t *testing.T) {
	out, err := exec.Command(s.Path, "describe").Output()
	if err != nil {
		t.Fatal(err)
	}
	var d contract.Descriptor
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		t.Fatal(err)
	}
	if d.ID == "" || d.Name == "" || d.Version == "" || d.Contract != protocol.Version || d.Logo.Data == "" || len(d.Connection.Fields) == 0 {
		t.Fatalf("incomplete descriptor: %+v", d)
	}
	s.guides(t, d.Connection)
	if r := d.ObjectStorage; r != nil {
		stored(t, *r)
		if r.Connection != nil {
			s.guides(t, *r.Connection)
			placeless(t, *r.Connection)
		}
	}
	if r := d.DNS; r != nil && r.Connection != nil {
		named(t, d.Connection, *r)
		s.guides(t, *r.Connection)
	}
	if r := d.Models; r != nil {
		answers(t, *r)
		s.guides(t, r.Connection)
		placeless(t, r.Connection)
	}
	for _, section := range d.Beta {
		if !(section == "dns" && d.DNS != nil || section == "models" && d.Models != nil) {
			t.Errorf("beta names %q, which the descriptor does not offer", section)
		}
	}
	needs := map[string]bool{"servers.create": d.Servers != nil, "networks.create": d.Networks != nil, "volumes.list": d.Volumes != nil,
		"dns.set": d.DNS != nil, "objectStorage.issueKey": d.ObjectStorage != nil && d.ObjectStorage.Provisioning == "full", "firewalls.create": d.Firewall.Backend == "managed"}
	for method, described := range needs {
		if slices.Contains(d.Methods, method) != described && !s.ReadOnly {
			t.Errorf("%s and its section of the descriptor disagree", method)
		}
	}
	for _, method := range []string{"connection.check", "resources.find", "resources.delete"} {
		if s.ReadOnly && method == "resources.delete" {
			continue
		}
		if !slices.Contains(d.Methods, method) {
			t.Errorf("%s is missing", method)
		}
	}
}

func (s Subject) ends(t *testing.T) {
	took, err := s.start(t).Close()
	if err != nil || took > 5*time.Second {
		t.Fatalf("took %s, %v", took, err)
	}
}

func (s Subject) secrets(t *testing.T) {
	p := s.start(t)
	raw, err := p.Call("connection.check", s.connection, struct{}{}, nil, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var report contract.ConnectionReport
	if err := json.Unmarshal(raw, &report); err != nil || report.Account.Fingerprint == "" {
		t.Fatalf("no account fingerprint: %s %v", raw, err)
	}
	wrong := *s.connection
	wrong.ID, wrong.Secrets = "other", map[string]string{}
	for k := range s.connection.Secrets {
		wrong.Secrets[k] = "not-the-secret-9876"
	}
	if _, err := p.Call("connection.check", &wrong, struct{}{}, nil, 20*time.Second); !protocol.Is(err, protocol.InvalidCredentials) {
		t.Errorf("a wrong credential answered %v", err)
	}
	for _, secret := range append([]string{"not-the-secret-9876"}, s.Secrets...) {
		if strings.Contains(p.Said.String()+p.Logs.String(), secret) {
			t.Errorf("a secret was written out")
		}
	}
}

func (s Subject) atOnce(t *testing.T) {
	p := s.start(t)
	failures := make(chan error, 20)
	for range 20 {
		go func() {
			_, err := p.Call("connection.check", s.connection, struct{}{}, nil, 20*time.Second)
			failures <- err
		}()
	}
	for range 20 {
		if err := <-failures; err != nil {
			t.Fatal(err)
		}
	}
}

func (s Subject) expect(t *testing.T, want int) {
	t.Helper()
	if got := s.world.Things(); len(got) != want {
		t.Fatalf("the account holds %d things instead of %d: %v", len(got), want, got)
	}
}

// clean deletes what an operation made, twice, and checks nothing is left.
func (s Subject) clean(t *testing.T, p *Process, resources []contract.Resource) {
	t.Helper()
	for i := range 2 {
		r := NewRecord("resources.delete", home, fmt.Sprintf("clean-%d", i), contract.DeleteResourcesParams{Resources: resources})
		if o := s.finish(t, p, r); o.State != contract.Done {
			t.Fatalf("cleaning failed: %v", o.Error)
		}
	}
	s.expect(t, 0)
}

func (s Subject) plain(t *testing.T, c Creation) int {
	t.Helper()
	s.world.SetFaults(Faults{})
	p := s.start(t)
	o := s.finish(t, p, NewRecord(c.Method, home, "key-1", c.Params))
	if o.State != contract.Done {
		t.Fatalf("%v", o.Error)
	}
	writes := s.world.Writes()
	s.expect(t, c.Things)
	if len(o.Resources) != c.Things {
		t.Fatalf("it reported %d resources instead of %d", len(o.Resources), c.Things)
	}
	found := s.find(t, p, home, "key-1")
	if len(found) != c.Things {
		t.Fatalf("resources.find saw %d of %d", len(found), c.Things)
	}
	s.clean(t, p, o.Resources)
	return writes
}

func (s Subject) find(t *testing.T, p *Process, installation, key string) []contract.Resource {
	t.Helper()
	raw, err := p.Call("resources.find", s.connection, contract.FindParams{Installation: installation, Key: key}, nil, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var f contract.FindResult
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f.Resources
}

// until drives an operation until the provider has made its nth change and the
// answer to it is lost.
func (s Subject) until(t *testing.T, p *Process, r *Record, n int) {
	t.Helper()
	lost := make(chan struct{})
	go func() {
		defer close(lost)
		for range 2000 {
			o, err := r.Advance(p, s.connection, 20*time.Second)
			if err != nil || o.State != contract.Running {
				return
			}
			time.Sleep(time.Duration(o.RetryAfterMs) * time.Millisecond)
		}
	}()
	deadline := time.Now().Add(20 * time.Second)
	for s.world.Writes() < n {
		if time.Now().After(deadline) {
			t.Fatalf("change %d never happened", n)
		}
		time.Sleep(time.Millisecond)
	}
	p.Kill()
	<-lost
}

func (s Subject) broken(t *testing.T, c Creation, f Faults, kill bool) {
	s.world.SetFaults(f)
	p := s.start(t)
	r := NewRecord(c.Method, home, "key-1", c.Params)
	if kill {
		s.until(t, p, r, f.HangAtWrite)
		p = s.start(t)
	}
	o := s.finish(t, p, r)
	if o.State != contract.Done {
		t.Fatalf("%v", o.Error)
	}
	s.expect(t, c.Things)
	if c.Usable != nil && !c.Usable(o.Value) {
		t.Fatalf("the result cannot be used: %s", o.Value)
	}
	s.clean(t, p, o.Resources)
}

// taken asks for a second thing of the same name: it is neither taken over nor
// made beside the first.
func (s Subject) taken(t *testing.T, c Creation) {
	s.world.SetFaults(Faults{})
	p := s.start(t)
	if o := s.finish(t, p, NewRecord(c.Method, home, "key-1", c.Params)); o.State != contract.Done {
		t.Fatalf("%v", o.Error)
	}
	o := s.finish(t, p, NewRecord(c.Method, home, "key-2", c.Params))
	if o.State != contract.Failed || o.Error == nil || o.Error.Code != protocol.Conflict || len(o.Resources) != 0 {
		t.Fatalf("answered %s %v", o.State, o.Error)
	}
	s.expect(t, c.Things)
}

// abandoned loses the module and everything Flui knew except the key, then
// cleans up with what resources.find sees.
func (s Subject) abandoned(t *testing.T, c Creation, n int) {
	s.world.SetFaults(Faults{HangAtWrite: n})
	s.until(t, s.start(t), NewRecord(c.Method, home, "key-1", c.Params), n)
	p := s.start(t)
	s.clean(t, p, s.find(t, p, home, "key-1"))
}

// hasty cleans up as soon as something was made, before the provider shows it.
func (s Subject) hasty(t *testing.T, c Creation) {
	s.world.SetFaults(Faults{Hidden: s.Hidden})
	p := s.start(t)
	r := NewRecord(c.Method, home, "key-1", c.Params)
	for range 100 {
		o, err := r.Advance(p, s.connection, 20*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if len(o.Resources) > 0 {
			s.clean(t, p, o.Resources)
			return
		}
		time.Sleep(time.Duration(o.RetryAfterMs) * time.Millisecond)
	}
	t.Fatal("nothing was made")
}

// again starts the same thing over with nothing but its key.
func (s Subject) again(t *testing.T, c Creation) {
	s.world.SetFaults(Faults{})
	p := s.start(t)
	for range 2 {
		if o := s.finish(t, p, NewRecord(c.Method, home, "key-1", c.Params)); o.State != contract.Done {
			t.Fatalf("%v", o.Error)
		}
	}
	s.expect(t, c.Things)
}

func (s Subject) neighbors(t *testing.T, c Creation) {
	s.world.SetFaults(Faults{})
	p := s.start(t)
	first := s.finish(t, p, NewRecord(c.Method, neighbor, "key-1", c.Params))
	if first.State != contract.Done {
		t.Fatalf("%v", first.Error)
	}
	if seen := s.find(t, p, home, ""); len(seen) != 0 {
		t.Fatalf("saw another installation's resources: %v", seen)
	}
	second := s.finish(t, p, NewRecord(c.Method, home, "key-1", c.Params))
	for _, mine := range second.Resources {
		if slices.ContainsFunc(first.Resources, func(r contract.Resource) bool { return r.ID == mine.ID && r.Type == mine.Type }) {
			t.Fatalf("took another installation's %s", mine.Type)
		}
	}
	before := len(s.world.Things())
	o := s.finish(t, p, NewRecord("resources.delete", home, "clean", contract.DeleteResourcesParams{Resources: first.Resources}))
	if o.State != contract.Failed || len(s.world.Things()) != before {
		t.Fatal("deleted another installation's resources")
	}
}

func (s Subject) newer(t *testing.T, c Creation) {
	s.world.SetFaults(Faults{})
	r := NewRecord(c.Method, home, "key-1", c.Params)
	r.Operation.Bookmark = json.RawMessage(`{"by":"99.0.0","format":99,"data":{}}`)
	if _, err := r.Advance(s.start(t), s.connection, 20*time.Second); !protocol.Is(err, protocol.NewerBookmark) {
		t.Fatalf("answered %v", err)
	}
	if s.world.Writes() != 0 {
		t.Fatal("it changed something")
	}
}

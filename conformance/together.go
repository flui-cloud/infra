package conformance

import (
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
)

// together deletes two servers in one operation: both have to be asked to go
// before the first is gone, or many of them would take as many times as long.
func (s Subject) together(t *testing.T, c Creation) {
	one, ok := c.Params.(contract.CreateServerParams)
	if !ok {
		t.Fatalf("%T are not the parameters of a server", c.Params)
	}
	two := one
	two.Name += "-too"
	two.Volumes = nil
	for _, v := range one.Volumes {
		v.Name += "-too"
		two.Volumes = append(two.Volumes, v)
	}
	if len(one.Networks) > 0 && one.Networks[0].Address != nil {
		address := *one.Networks[0].Address
		address.IP += "1"
		two.Networks = []contract.ServerNetwork{{Address: &address}}
	}
	s.world.SetFaults(Faults{})
	p := s.start(t)
	all := []contract.Resource{}
	for key, params := range map[string]contract.CreateServerParams{"key-1": one, "key-2": two} {
		o := s.finish(t, p, NewRecord(c.Method, home, key, params))
		if o.State != contract.Done {
			t.Fatalf("%v", o.Error)
		}
		all = append(all, o.Resources...)
	}
	// A module can leave a server alone while its system comes up.
	time.Sleep(200 * time.Millisecond)
	s.world.SetFaults(Faults{})
	r := NewRecord("resources.delete", home, "clean", contract.DeleteResourcesParams{Resources: all})
	for s.world.Writes() == 0 {
		o, err := r.Advance(p, s.connection, 20*time.Second)
		if err != nil || o.State != contract.Running {
			t.Fatalf("%+v %v", o, err)
		}
	}
	if s.world.Writes() < 2 {
		t.Fatal("the second server waits for the first to be gone")
	}
	if o := s.finish(t, p, r); o.State != contract.Done {
		t.Fatalf("%v", o.Error)
	}
	s.expect(t, 0)
}

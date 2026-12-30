package steps

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

func things(t contract.ResourceType, n int) []contract.Resource {
	out := []contract.Resource{}
	for i := range n {
		out = append(out, contract.Resource{Ref: contract.Ref{ID: string(t) + strconv.Itoa(i)}, Type: t})
	}
	return out
}

func TestDrain(t *testing.T) {
	order := []contract.ResourceType{contract.TypeServer, contract.TypeVolume}
	op := &Op[params, state]{Resources: slices.Concat(things(contract.TypeVolume, 2), things(contract.TypeServer, 12))}
	asked, gone := []string{}, map[string]bool{}
	round := func() Next {
		t.Helper()
		asked = nil
		next, err := Drain(op, "do", order, func(r *contract.Resource) (Next, error) {
			if gone[r.ID] {
				op.Forget(r.Type, r.ID)
				return Go("do"), nil
			}
			asked = append(asked, r.ID)
			return Wait(time.Second, time.Minute, "Deleting", nil), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	if next := round(); len(asked) != atOnce || next.wait != time.Second || slices.Contains(asked, "volume0") {
		t.Fatalf("asked %v, then %+v", asked, next)
	}
	gone["server3"], gone["server4"] = true, true
	if next := round(); next.to != "do" || op.count(contract.TypeServer) != 10 {
		t.Fatalf("%d servers left, then %+v", op.count(contract.TypeServer), next)
	}
	if round(); !slices.Contains(asked, "server11") || slices.Contains(asked, "volume0") {
		t.Fatalf("asked %v", asked)
	}
	for _, r := range op.Resources {
		gone[r.ID] = r.Type == contract.TypeServer
	}
	round()
	if round(); !slices.Equal(asked, []string{"volume0", "volume1"}) {
		t.Fatalf("asked %v", asked)
	}
	gone["volume0"], gone["volume1"] = true, true
	round()
	if next := round(); !next.done {
		t.Fatalf("%+v with %v left", next, op.Resources)
	}
}

func TestDrainKeepsTheShorterWaitAndStopsAtARefusal(t *testing.T) {
	op := &Op[params, state]{Resources: things(contract.TypeServer, 3)}
	limits := map[string]time.Duration{"server0": time.Hour, "server1": time.Minute, "server2": time.Hour}
	next, err := Drain(op, "do", []contract.ResourceType{contract.TypeServer}, func(r *contract.Resource) (Next, error) {
		return Wait(time.Second, limits[r.ID], r.ID, nil), nil
	})
	if err != nil || next.progress != "server1" {
		t.Fatalf("%+v %v", next, err)
	}
	_, err = Drain(op, "do", []contract.ResourceType{contract.TypeServer}, func(*contract.Resource) (Next, error) {
		return Next{}, protocol.Invalid("resources", "Not ours.")
	})
	if err == nil {
		t.Fatal("a refusal was lost")
	}
}

package vultr

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
)

// TestPrices reads the list of plans for what the library leaves out. With
// PLANS it reads the one Vultr publishes today.
func TestPrices(t *testing.T) {
	file := os.Getenv("PLANS")
	if file == "" {
		file = "testdata/plans.json"
	}
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var said struct {
		Plans []govultr.Plan `json:"plans"`
	}
	if err := json.Unmarshal(body, &said); err != nil {
		t.Fatal(err)
	}
	prices, seen, elsewhere := readPrices(body), 0, 0
	for _, p := range said.Plans {
		if !usable(p) {
			continue
		}
		seen++
		for _, region := range p.Locations {
			cost := prices[p.ID].in(region)
			month, _ := cost.Monthly.Float64()
			hour, _ := cost.Hourly.Float64()
			// A month is 672 hours at most, give or take the rounding.
			if hour <= 0 || month <= 0 || month/hour < 500 || month/hour > 900 {
				t.Errorf("%s in %s: %v a month, %v an hour", p.ID, region, cost.Monthly, cost.Hourly)
			}
			if cost != prices[p.ID].price {
				elsewhere++
			}
		}
	}
	if seen == 0 || elsewhere == 0 {
		t.Fatalf("%d plans, %d prices that change with the region: the list has another shape", seen, elsewhere)
	}
}

func TestMarks(t *testing.T) {
	labels := contract.Labels{contract.LabelManagedBy: contract.ManagedByFlui, contract.LabelInstallation: "a b", contract.LabelKey: "network/ams/x=1", "other k": "é] +%"}
	line, err := text("my [flui x", labels)
	if err != nil {
		t.Fatal(err)
	}
	name, back := marked(line)
	if name != "my [flui x" || len(back) != len(labels) || !module.Has(back, labels) {
		t.Fatalf("%q: %q %v", line, name, back)
	}
	for _, by := range []string{"by hand", "x [flui i=%zz]", strings.TrimSuffix(line, "]")} {
		if name, l := marked(by); name != by || len(l) != 0 {
			t.Fatalf("%q read as %q %v", by, name, l)
		}
	}
	real := contract.Labels{contract.LabelManagedBy: contract.ManagedByFlui, contract.LabelInstallation: strings.Repeat("0", 36), contract.LabelRole: "main",
		contract.LabelKey: "server/" + strings.Repeat("0", 36) + "/flui-control-cluster-1", "flui-cluster-id": strings.Repeat("0", 36)}
	if _, err := text("flui-control-cluster-1-volume", real); err != nil {
		t.Fatal(err)
	}
}

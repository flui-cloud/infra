package conformance

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakegoogle"
	"github.com/flui-cloud/infra/protocol"
)

func TestGoogleReading(t *testing.T) {
	t.Parallel()
	try := onGoogle(t)
	try("machines", func(t *testing.T, c *googleCase) {
		var m contract.MachinesResult
		c.told("catalogue.machines", contract.MachinesParams{}, &m)
		names := []string{}
		for _, one := range m.Machines {
			names = append(names, one.ID)
		}
		if !slices.Equal(names, []string{"e2-micro", "e2-medium", "c4a-standard-1", "n4-standard-2"}) {
			t.Fatalf("%v", names)
		}
		micro, medium, arm, odd := m.Machines[0], m.Machines[1], m.Machines[2], m.Machines[3]
		// A quarter of a processor and 1 GB; one processor and 4 GB.
		if micro.Offers[0].Hourly.Net != "0.009221" || medium.Offers[0].Hourly.Net != "0.036884" || medium.Offers[1].Hourly.Net != "0.038874" || medium.CPU != "shared" || medium.MemoryGb != 4 ||
			len(medium.Offers[0].Zones) != 3 || !medium.Offers[0].Orderable {
			t.Fatalf("%+v %+v", micro, medium)
		}
		if arm.Architecture != contract.ARM || arm.Offers[0].Hourly.Net != "0.051" || odd.Offers[0].Hourly != nil {
			t.Fatalf("%+v %+v", arm, odd)
		}
		if c.told("catalogue.machines", contract.MachinesParams{Location: "europe-west4-c"}, &m); len(m.Machines) != 2 || m.Machines[0].Offers[0].Location != "europe-west4" {
			t.Fatalf("%+v", m)
		}
		var p contract.PricesResult
		if c.told("catalogue.prices", contract.PricesParams{Location: "europe-west4-a"}, &p); p.VolumePerGbMonth.Net != "0.11" || p.AddressPerHour.Net != "0.005" {
			t.Fatalf("%+v", p)
		}
	})
	try("a project", func(t *testing.T, c *googleCase) {
		var r contract.ConnectionReport
		c.told("connection.check", nil, &r)
		if r.Account.Fingerprint != "google:440055006600" || r.Account.Label != fakegoogle.Project || len(r.Locations) != 2 || r.Locations[0].Name != "Eemshaven" || !r.Locations[0].Available ||
			len(r.Limits) != 3 || r.Limits[0].Max != 12 || r.Limits[1].Location != "europe-west4" || len(r.Warnings) != 0 {
			t.Fatalf("%+v", r)
		}
	})
	try("no price list", func(t *testing.T, c *googleCase) {
		f := quickGoogle
		f.Off = []string{"cloudbilling"}
		c.cloud.SetFaults(f)
		var r contract.ConnectionReport
		if c.told("connection.check", nil, &r); len(r.Warnings) != 1 || r.Warnings[0].Code != "no_prices" {
			t.Fatalf("%+v", r)
		}
		var m contract.MachinesResult
		if c.told("catalogue.machines", contract.MachinesParams{}, &m); len(m.Machines) != 4 || m.Machines[0].Offers[0].Hourly != nil {
			t.Fatalf("%+v", m)
		}
	})
	try("Compute Engine is off", func(t *testing.T, c *googleCase) {
		c.cloud.SetFaults(fakegoogle.Faults{Off: []string{"compute"}})
		if err := c.ask("connection.check", nil, nil); !protocol.Is(err, protocol.PermissionDenied) || !strings.Contains(err.Error(), "is off in this project") {
			t.Fatalf("%v", err)
		}
	})
	try("credentials that are not one", func(t *testing.T, c *googleCase) {
		good := c.connection.Secrets["serviceAccountKey"]
		for says, key := range map[string]string{"needs the key": " ", "not the key of a service account": `{"type":"authorized_user","client_email":"x"}`, "could not be read": strings.Replace(good, "BEGIN PRIVATE", "BEGIN", 1)} {
			c.connection.Secrets["serviceAccountKey"] = key
			if err := c.ask("connection.check", nil, nil); !protocol.Is(err, protocol.InvalidCredentials) || !strings.Contains(err.Error(), says) {
				t.Fatalf("%v", err)
			}
		}
		c.connection.Secrets["serviceAccountKey"] = good
		c.connection.Settings["project"] = "Not a project/.."
		if err := c.ask("connection.check", nil, nil); !protocol.Is(err, protocol.InvalidRequest) {
			t.Fatalf("%v", err)
		}
		c.connection.Settings["project"], c.connection.Settings["address"] = "", "http://example.com"
		if err := c.ask("connection.check", nil, nil); !protocol.Is(err, protocol.InvalidRequest) {
			t.Fatalf("%v", err)
		}
	})
	try("the price list outlives who asked for it", func(t *testing.T, c *googleCase) {
		if _, err := c.p.Call("catalogue.machines", c.connection, contract.MachinesParams{}, nil, 8*time.Millisecond); !protocol.Is(err, protocol.Timeout) {
			t.Skipf("this computer was faster: %v", err)
		}
		c.told("catalogue.machines", contract.MachinesParams{}, nil)
	})
}

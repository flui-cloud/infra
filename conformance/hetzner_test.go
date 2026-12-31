package conformance

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakehetzner"
	"github.com/flui-cloud/infra/protocol"
)

type readOnly struct{}

func (readOnly) SetFaults(Faults) {}
func (readOnly) Writes() int      { return 0 }
func (readOnly) Things() []string { return nil }

func hetznerAccount(t *testing.T, change func(*fakehetzner.Account)) *protocol.Connection {
	account := fakehetzner.New()
	if change != nil {
		change(account)
	}
	s := httptest.NewServer(account)
	t.Cleanup(s.Close)
	return &protocol.Connection{ID: "c", Secrets: map[string]string{"token": fakehetzner.Token}, Settings: map[string]string{"address": s.URL}}
}

func TestHetzner(t *testing.T) {
	t.Parallel()
	path := build(t, "flui-provider-hetzner", nil)
	Run(t, Subject{Path: path, ReadOnly: true, Secrets: []string{fakehetzner.Token},
		New: func(t *testing.T) (World, *protocol.Connection) { return readOnly{}, hetznerAccount(t, nil) }})

	ask := func(t *testing.T, c *protocol.Connection, method string, params, out any) error {
		t.Helper()
		p, err := Start(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Kill)
		raw, err := p.Call(method, c, params, nil, 10*time.Second)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	must := func(t *testing.T, method string, params, out any) {
		t.Helper()
		if err := ask(t, hetznerAccount(t, nil), method, params, out); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}

	t.Run("sizes are named as servers name them, each place with its own answer", func(t *testing.T) {
		var got contract.MachinesResult
		must(t, "catalogue.machines", contract.MachinesParams{}, &got)
		if len(got.Machines) != 3 {
			t.Fatalf("%d sizes: the list has more than one page", len(got.Machines))
		}
		cx, arm, old := got.Machines[0], got.Machines[1], got.Machines[2]
		if cx.ID != "cx23" || cx.Deprecation != nil || cx.Offers[0].Hourly.Net != "0.0056" || !*cx.Offers[0].Available || *cx.Offers[1].Available {
			t.Errorf("cx23: %+v", cx)
		}
		if arm.Architecture != contract.ARM || arm.Deprecation != nil || !*arm.Offers[0].Available || arm.Offers[1].Deprecation == nil || !arm.Offers[1].Orderable {
			t.Errorf("a size leaving one place only: %+v", arm)
		}
		if old.Deprecation == nil || old.Deprecation.UnavailableAt.Year() != 2099 || old.Offers[0].Orderable || old.Offers[0].Reason == "" {
			t.Errorf("a size leaving everywhere: %+v", old)
		}
		must(t, "catalogue.machines", contract.MachinesParams{Location: "sin"}, &got)
		if len(got.Machines) != 0 {
			t.Errorf("sizes sold nowhere near: %+v", got.Machines)
		}
	})
	t.Run("a server", func(t *testing.T) {
		var s contract.Server
		must(t, "servers.get", contract.RefParams{Ref: contract.Ref{ID: "1001"}}, &s)
		if s.Machine != "cx23" || s.Location != "fsn1" || s.Addresses.Public4 != "203.0.113.10" || s.Addresses.Public6 != "2001:db8:1:2::1" ||
			s.Addresses.Private[0] != (contract.PrivateAddress{Network: "3001", IP: "10.0.1.2"}) || len(s.Volumes) != 1 || s.Volumes[0].Device == "" {
			t.Errorf("%+v", s)
		}
		s = contract.Server{}
		must(t, "servers.get", contract.RefParams{Ref: contract.Ref{ID: "1002"}}, &s)
		if s.Status != contract.ServerStopped || s.ProviderStatus != "off" || !s.Rescue || s.Addresses.Public4 != "" {
			t.Errorf("%+v", s)
		}
		for _, id := range []string{"999", "../volumes/2001", ""} {
			if err := ask(t, hetznerAccount(t, nil), "servers.get", contract.RefParams{Ref: contract.Ref{ID: id}}, &s); !protocol.Is(err, protocol.NotFound) {
				t.Errorf("%q answered %v", id, err)
			}
		}
	})
	t.Run("a volume says its server in the old field and in the new one", func(t *testing.T) {
		for _, on := range []fakehetzner.M{{"server": 1001}, {"server": nil, "assignee": fakehetzner.M{"id": 1001, "type": "server"}}, {"server": 1001, "assignee": fakehetzner.M{"id": 1001, "type": "server"}}} {
			c := hetznerAccount(t, func(a *fakehetzner.Account) {
				one := a.Lists["volumes"][0]
				delete(one, "assignee")
				maps.Copy(one, on)
			})
			var v contract.VolumesResult
			if err := ask(t, c, "volumes.list", contract.ListParams{}, &v); err != nil || v.Volumes[0].Server != "1001" || v.Volumes[1].Server != "" {
				t.Errorf("%v: %+v %v", on, v.Volumes, err)
			}
			var s contract.Server
			if err := ask(t, c, "servers.get", contract.RefParams{Ref: contract.Ref{ID: "1001"}}, &s); err != nil || len(s.Volumes) != 1 {
				t.Errorf("%v: %+v %v", on, s.Volumes, err)
			}
		}
	})
	t.Run("a server moving to another size", func(t *testing.T) {
		c := hetznerAccount(t, func(a *fakehetzner.Account) { a.Lists["servers"][0]["status"] = "migrating" })
		var s contract.Server
		if err := ask(t, c, "servers.get", contract.RefParams{Ref: contract.Ref{ID: "1001"}}, &s); err != nil || s.Status != contract.ServerRebuilding || s.ProviderStatus != "migrating" {
			t.Errorf("%+v %v", s, err)
		}
	})
	t.Run("labels choose", func(t *testing.T) {
		var v contract.VolumesResult
		must(t, "volumes.list", contract.ListParams{Labels: contract.Labels{"managed-by": "flui-cloud", "flui-cluster-id": "c1"}}, &v)
		if len(v.Volumes) != 1 || v.Volumes[0].ID != "2001" || v.Volumes[0].Server != "1001" {
			t.Errorf("%+v", v)
		}
	})
	t.Run("a firewall names each server once", func(t *testing.T) {
		var f contract.FirewallsResult
		must(t, "firewalls.list", contract.ListParams{}, &f)
		one := f.Firewalls[0]
		if !slices.Equal(one.Servers, []string{"1001", "1002"}) || len(one.Rules[0].Peers) != 2 || !slices.Equal(one.Rules[1].Peers, []string{"0.0.0.0/0"}) {
			t.Errorf("%+v", one)
		}
	})
	t.Run("a domain", func(t *testing.T) {
		var r contract.DNSRecordsResult
		must(t, "dns.records", contract.DNSRecordsParams{Zone: "6001"}, &r)
		if len(r.Records) != 3 || r.Records[1].ID != "@/A:203.0.113.11" || r.Records[2].TTL != 0 || r.Records[2].Labels == nil {
			t.Errorf("%+v", r)
		}
		must(t, "dns.records", contract.DNSRecordsParams{Zone: "6001", Name: "www", Type: "CNAME"}, &r)
		if len(r.Records) != 1 {
			t.Errorf("%+v", r)
		}
	})
	t.Run("only what this installation made", func(t *testing.T) {
		var r contract.FindResult
		must(t, "resources.find", contract.FindParams{Installation: "home"}, &r)
		if len(r.Resources) != 5 {
			t.Errorf("%+v", r)
		}
		must(t, "resources.find", contract.FindParams{Installation: "home", Key: "another"}, &r)
		if len(r.Resources) != 0 {
			t.Errorf("%+v", r)
		}
		must(t, "resources.find", contract.FindParams{Installation: "elsewhere"}, &r)
		if len(r.Resources) != 0 {
			t.Errorf("%+v", r)
		}
	})
	t.Run("traffic and prices", func(t *testing.T) {
		var u contract.Traffic
		must(t, "usage.traffic", contract.RefParams{Ref: contract.Ref{ID: "1001"}}, &u)
		if u.OutboundBytes != 1000 || u.InboundBytes != 2000 || u.From.Day() != 1 {
			t.Errorf("%+v", u)
		}
		var p contract.PricesResult
		must(t, "catalogue.prices", contract.PricesParams{}, &p)
		if p.VolumePerGbMonth.Net != "0.0440" || p.AddressPerHour.Net != "0.0008" || p.AddressPerMonth.Net != "0.5000" || p.VATRate != "19.00" {
			t.Errorf("%+v", p)
		}
	})
	t.Run("what Hetzner refuses", func(t *testing.T) {
		for _, c := range []struct {
			status int
			code   string
			want   protocol.Code
			retry  bool
		}{{403, "resource_limit_exceeded", protocol.Quota, false}, {422, "placement_error", protocol.Capacity, true}, {403, "forbidden", protocol.PermissionDenied, false},
			{409, "uniqueness_error", protocol.Conflict, false}, {423, "locked", protocol.Conflict, true}, {423, "protected", protocol.Conflict, false}, {403, "maintenance", protocol.Unavailable, true}, {429, "rate_limit_exceeded", protocol.RateLimited, true},
			{500, "server_error", protocol.Unavailable, true}} {
			account := hetznerAccount(t, func(a *fakehetzner.Account) {
				a.Broken = func(w http.ResponseWriter) bool {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("RateLimit-Reset", strconv.FormatInt(time.Now().Add(20*time.Second).Unix(), 10))
					w.WriteHeader(c.status)
					_, _ = w.Write([]byte(`{"error":{"code":"` + c.code + `","message":"words"}}`))
					return true
				}
			})
			err := ask(t, account, "servers.list", contract.ListParams{}, nil)
			e, ok := err.(*protocol.Error)
			if !ok || e.Code != c.want || e.Retryable != c.retry || e.Provider.Code != c.code || strings.Contains(e.Message, "://") {
				t.Errorf("%s: %+v", c.code, err)
			}
			if c.status == 429 && (e.RetryAfterMs < 15000 || e.RetryAfterMs > 20000) {
				t.Errorf("waits %d ms", e.RetryAfterMs)
			}
		}
	})
	t.Run("a refusal without words", func(t *testing.T) {
		for status, want := range map[int]protocol.Code{401: protocol.InvalidCredentials, 403: protocol.PermissionDenied, 404: protocol.NotFound, 429: protocol.RateLimited, 502: protocol.Unavailable} {
			account := hetznerAccount(t, func(a *fakehetzner.Account) {
				a.Broken = func(w http.ResponseWriter) bool {
					w.Header().Set("Retry-After", "7")
					saying(status, "text/html", "<html>")(w, nil)
					return true
				}
			})
			err := ask(t, account, "servers.list", contract.ListParams{}, nil)
			if e, ok := err.(*protocol.Error); !ok || e.Code != want || status == 429 && e.RetryAfterMs != 7000 {
				t.Errorf("%d: %+v", status, err)
			}
		}
	})
}

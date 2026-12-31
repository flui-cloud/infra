package solver

import (
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cert-manager/cert-manager/pkg/acme/webhook/apis/acme/v1alpha1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakecloud"
	"github.com/flui-cloud/infra/internal/fakehetzner"
)

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the domain holds %q instead of %q", got, want)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// atOnce answers the challenges of one name at the same moment.
func atOnce(t *testing.T, do func(*v1alpha1.ChallengeRequest) error, provider string, keys []string) {
	t.Helper()
	var running sync.WaitGroup
	for _, key := range keys {
		running.Go(func() {
			if err := do(challenge(provider, key)); err != nil {
				t.Errorf("%s: %v", key, err)
			}
		})
	}
	running.Wait()
}

var several = []string{"a", "b", "c", "d", "e", "f", "g", "h"}

func TestChallengesOfTheSimulatedProvider(t *testing.T) {
	library := modules(t, map[string]*contract.ConnectionField{"fake": nil})
	open := func(t *testing.T) (*Solver, *cluster, *fakecloud.Cloud) {
		c := newCluster(t)
		cloud := simulated(t, c)
		return ready(t, library, c), c, cloud
	}
	one, two := prefix+" TXT "+first, prefix+" TXT "+second

	t.Run("a domain and its wildcard", func(t *testing.T) {
		s, _, cloud := open(t)
		must(t, s.Present(challenge("fake", first)))
		must(t, s.Present(challenge("fake", second)))
		must(t, s.Present(challenge("fake", first)))
		same(t, values(cloud), one, two)
		must(t, s.CleanUp(challenge("fake", first)))
		must(t, s.CleanUp(challenge("fake", first)))
		same(t, values(cloud), two)
		must(t, s.CleanUp(challenge("fake", second)))
		same(t, values(cloud))
	})
	t.Run("at the same moment", func(t *testing.T) {
		s, _, cloud := open(t)
		atOnce(t, s.Present, "fake", several)
		if len(values(cloud)) != len(several) {
			t.Fatal(values(cloud))
		}
		atOnce(t, s.CleanUp, "fake", several[1:])
		same(t, values(cloud), prefix+" TXT a")
	})
	t.Run("an answer that was lost", func(t *testing.T) {
		s, _, cloud := open(t)
		s.allowed = 4 * time.Second
		cloud.SetFaults(fakecloud.Faults{HangAtWrite: 1})
		if err := s.Present(challenge("fake", first)); err == nil {
			t.Fatal("a lost answer was taken for a success")
		}
		must(t, s.Present(challenge("fake", first)))
		same(t, values(cloud), one)
	})
	t.Run("a changed credential", func(t *testing.T) {
		s, c, cloud := open(t)
		good := c.secrets[namespace+"/flui-dns-fake"]
		c.put("flui-dns-fake", map[string]string{"token": "stale-token-0123456789", "endpoint": good["endpoint"]})
		err := s.Present(challenge("fake", first))
		if err == nil || strings.Contains(err.Error(), "stale-token") {
			t.Fatalf("%v", err)
		}
		c.put("flui-dns-fake", good)
		must(t, s.Present(challenge("fake", first)))
		same(t, values(cloud), one)
	})
	t.Run("a clean-up that can still succeed", func(t *testing.T) {
		s, c, cloud := open(t)
		must(t, s.Present(challenge("fake", first)))
		good := c.secrets[namespace+"/flui-dns-fake"]
		c.put("flui-dns-fake", map[string]string{"token": "stale-token-0123456789", "endpoint": good["endpoint"]})
		if err := s.CleanUp(challenge("fake", first)); err == nil {
			t.Fatal("a rejected credential was taken for a success")
		}
		c.put("flui-dns-fake", good)
		if err := New(library, namespace).CleanUp(challenge("fake", first)); err == nil {
			t.Fatal("a solver that is still starting said it cleaned up")
		}
		same(t, values(cloud), one)
		must(t, s.CleanUp(challenge("fake", first)))
		same(t, values(cloud))
	})
	t.Run("a credential removed before the clean-up", func(t *testing.T) {
		s, c, cloud := open(t)
		must(t, s.Present(challenge("fake", first)))
		c.remove("flui-dns-fake")
		must(t, s.CleanUp(challenge("fake", first)))
		same(t, values(cloud), one)
	})
	t.Run("refusals", func(t *testing.T) {
		for name, try := range map[string]struct {
			change func(*v1alpha1.ChallengeRequest)
			says   string
		}{
			"another name":         {func(ch *v1alpha1.ChallengeRequest) { ch.ResolvedFQDN = "www.example.test." }, "left alone"},
			"the domain itself":    {func(ch *v1alpha1.ChallengeRequest) { ch.ResolvedFQDN = "example.test." }, "left alone"},
			"a name that begins":   {func(ch *v1alpha1.ChallengeRequest) { ch.ResolvedFQDN = prefix + "x.example.test." }, "left alone"},
			"a name further in":    {func(ch *v1alpha1.ChallengeRequest) { ch.ResolvedFQDN = "www." + prefix + ".example.test." }, "left alone"},
			"another domain":       {func(ch *v1alpha1.ChallengeRequest) { ch.ResolvedZone = "ample.test." }, "not a name of"},
			"no domain":            {func(ch *v1alpha1.ChallengeRequest) { ch.ResolvedZone = "" }, "does not name a domain"},
			"a path in the name":   {func(ch *v1alpha1.ChallengeRequest) { ch.ResolvedFQDN = prefix + ".a/../b.example.test." }, "does not name a domain"},
			"no key":               {func(ch *v1alpha1.ChallengeRequest) { ch.Key = "" }, "no valid key"},
			"a key that is quoted": {func(ch *v1alpha1.ChallengeRequest) { ch.Key = `a" "b` }, "no valid key"},
			"another challenge":    {func(ch *v1alpha1.ChallengeRequest) { ch.Type = "http-01" }, "not a challenge"},
			"another namespace":    {func(ch *v1alpha1.ChallengeRequest) { ch.ResourceNamespace = "tenant" }, "only a ClusterIssuer"},
			"no config":            {func(ch *v1alpha1.ChallengeRequest) { ch.Config = nil }, "no config"},
			"a program":            {withConfig(`{"provider":"../../bin/sh","credentialSecretRef":{"name":"flui-dns-fake"}}`), "not one of those here"},
			"a provider not here":  {withConfig(`{"provider":"hetzner","credentialSecretRef":{"name":"flui-dns-fake"}}`), "not one of those here"},
			"an unknown setting":   {withConfig(`{"provider":"fake","path":"/bin/sh","credentialSecretRef":{"name":"flui-dns-fake"}}`), "could not be read"},
			"no Secret":            {withConfig(`{"provider":"fake"}`), "has to name a Secret"},
			"a Secret elsewhere":   {withConfig(`{"provider":"fake","credentialSecretRef":{"name":"../../tenant/secrets/x"}}`), "has to name a Secret"},
			"a missing Secret":     {withConfig(`{"provider":"fake","credentialSecretRef":{"name":"flui-dns-other"}}`), "not found"},
			"a forbidden Secret":   {withConfig(`{"provider":"fake","credentialSecretRef":{"name":"other"}}`), "forbidden"},
			"an incomplete Secret": {withConfig(`{"provider":"fake","credentialSecretRef":{"name":"flui-dns-empty"}}`), `has no "token"`},
		} {
			t.Run(name, func(t *testing.T) {
				s, c, cloud := open(t)
				c.put("flui-dns-empty", map[string]string{"apiKey": "x"})
				ch := challenge("fake", first)
				try.change(ch)
				if err := s.Present(ch); err == nil || !strings.Contains(err.Error(), try.says) {
					t.Fatalf("%v does not say %q", err, try.says)
				}
				must(t, s.CleanUp(ch))
				if cloud.Writes() != 0 {
					t.Fatal("something was written")
				}
			})
		}
	})
}

func withConfig(raw string) func(*v1alpha1.ChallengeRequest) {
	return func(ch *v1alpha1.ChallengeRequest) { ch.Config = &apiextensionsv1.JSON{Raw: []byte(raw)} }
}

func TestNamesOfAChallenge(t *testing.T) {
	for full, want := range map[string]record{
		"_acme-challenge.example.test.":     {"example.test", "_acme-challenge", first},
		"_acme-challenge.App.Example.Test.": {"example.test", "_acme-challenge.app", first},
	} {
		ch := challenge("fake", first)
		ch.ResolvedFQDN = full
		if got, err := readRecord(ch); err != nil || got != want {
			t.Errorf("%s: %+v %v", full, got, err)
		}
	}
	ch := challenge("fake", first)
	ch.ResolvedZone = ch.ResolvedFQDN
	if got, err := readRecord(ch); err != nil || got != (record{"_acme-challenge.example.test", "@", first}) {
		t.Errorf("a domain of its own: %+v %v", got, err)
	}
}

// Hetzner keeps the values of a name together and gives them back in quotes.
func TestChallengesAtHetzner(t *testing.T) {
	library := modules(t, map[string]*contract.ConnectionField{"hetzner": {Key: "address"}})
	account := fakehetzner.New()
	server := httptest.NewServer(account)
	t.Cleanup(server.Close)
	c := newCluster(t)
	c.put("flui-dns-hetzner", map[string]string{"token": fakehetzner.Token, "address": server.URL})
	s := ready(t, library, c)
	held := func() []string {
		out := []string{}
		for _, set := range account.Lists["rrsets"] {
			if set["name"] != prefix {
				continue
			}
			for _, r := range set["records"].([]fakehetzner.M) {
				out = append(out, r["value"].(string))
			}
		}
		slices.Sort(out)
		return out
	}
	before := len(account.Lists["rrsets"])
	must(t, s.Present(challenge("hetzner", first)))
	must(t, s.Present(challenge("hetzner", second)))
	must(t, s.Present(challenge("hetzner", second)))
	same(t, held(), `"`+first+`"`, `"`+second+`"`)
	must(t, s.CleanUp(challenge("hetzner", first)))
	same(t, held(), `"`+second+`"`)
	must(t, s.CleanUp(challenge("hetzner", second)))
	must(t, s.CleanUp(challenge("hetzner", second)))
	same(t, held())
	atOnce(t, s.Present, "hetzner", several)
	same(t, held(), `"a"`, `"b"`, `"c"`, `"d"`, `"e"`, `"f"`, `"g"`, `"h"`)
	atOnce(t, s.CleanUp, "hetzner", several[1:])
	same(t, held(), `"a"`)
	must(t, s.CleanUp(challenge("hetzner", "a")))
	same(t, held())
	if len(account.Lists["rrsets"]) != before {
		t.Fatal("other names of the domain changed")
	}
}

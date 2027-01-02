package fakeoracle

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Zone is the public domain of the account. Hidden is one only its own
// networks see, and Copied one written somewhere else.
const (
	Zone   = "example.test"
	Hidden = "inside.test"
	Copied = "copied.test"
)

const (
	zoneID  = "ocid1.dns-zone.oc1..aaaaexample"
	dnsBase = "/{region}/20180115/zones"
)

func hosted(name, scope, kind, state, id string) M {
	return M{"id": id, "name": name, "scope": scope, "zoneType": kind, "lifecycleState": state, "compartmentId": Tenancy, "self": "x", "version": "1", "serial": 1,
		"timeCreated": "2027-01-01T00:00:00Z", "isProtected": false, "freeformTags": M{}, "definedTags": M{}, "resolutionMode": "STATIC", "dnssecState": "DISABLED"}
}

// recordSet is every value of one name and type. Its version is a number of
// the whole domain.
type recordSet struct {
	name, kind string
	ttl        int
	values     []string
	version    int
}

func firstRecords() []recordSet {
	return []recordSet{
		{Zone, "A", 300, []string{"203.0.113.10", "203.0.113.11"}, 1},
		{Zone, "NS", 86400, []string{"ns1.p201.dns.oraclecloud.net."}, 1},
		{Zone, "SOA", 300, []string{"ns1.p201.dns.oraclecloud.net. hostmaster.example.test. 1 3600 600 604800 1800"}, 1},
		{"www." + Zone, "CNAME", 300, []string{"example.test."}, 1},
	}
}

func (c *Cloud) domains() {
	all := []M{hosted(Zone, "GLOBAL", "PRIMARY", "ACTIVE", zoneID), hosted(Hidden, "PRIVATE", "PRIMARY", "ACTIVE", zoneID+"2"),
		hosted(Copied, "GLOBAL", "SECONDARY", "ACTIVE", zoneID+"3"), hosted("gone.test", "GLOBAL", "PRIMARY", "DELETED", zoneID+"4")}
	c.dnsList("GET "+dnsBase, func(r *http.Request) ([]M, bool) {
		q := r.URL.Query()
		return slices.DeleteFunc(slices.Clone(all), func(z M) bool {
			return q.Get("name") != "" && z["name"] != q.Get("name") || q.Get("scope") != "" && z["scope"] != q.Get("scope")
		}), q.Get("compartmentId") == Tenancy
	})
	c.dnsList("GET "+dnsBase+"/{zone}/records", func(r *http.Request) ([]M, bool) {
		q, out := r.URL.Query(), []M{}
		for _, s := range c.sets {
			if (q.Get("domain") == "" || q.Get("domain") == s.name) && (q.Get("rtype") == "" || q.Get("rtype") == s.kind) {
				out = append(out, s.view()...)
			}
		}
		return out, written(r)
	})
	c.mux.HandleFunc("PATCH "+dnsBase+"/{zone}/records/{domain}/{rtype}", func(w http.ResponseWriter, r *http.Request) {
		var ask struct{ Items []operation }
		_ = json.NewDecoder(r.Body).Decode(&ask)
		c.mu.Lock()
		made, failure := recordSet{}, hidden()
		if written(r) && !c.faults.Blind && !c.faults.NoDeleting {
			made, failure = c.patched(r.PathValue("domain"), r.PathValue("rtype"), ask.Items)
		}
		if failure == nil {
			c.writes++
			c.Calls, c.Bodies = append(c.Calls, "patch records"), append(c.Bodies, nil)
		}
		c.mu.Unlock()
		if failure != nil {
			fail(w, *failure)
			return
		}
		answer(w, 200, M{"items": made.view()})
	})
}

// written says that the zone is the public one, by its name or its id. A
// private one needs to be said, and is not here.
func written(r *http.Request) bool {
	zone := r.PathValue("zone")
	return (zone == Zone || zone == zoneID) && r.URL.Query().Get("compartmentId") == Tenancy && r.URL.Query().Get("scope") == "GLOBAL"
}

func (s recordSet) view() []M {
	out := []M{}
	for _, v := range s.values {
		out = append(out, M{"domain": s.name, "rtype": s.kind, "rdata": v, "ttl": s.ttl, "rrsetVersion": strconv.Itoa(s.version), "recordHash": "h", "isProtected": s.kind == "SOA"})
	}
	return out
}

func (c *Cloud) dnsList(pattern string, all func(r *http.Request) ([]M, bool)) {
	c.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		out, may := all(r)
		may = may && !c.faults.Blind
		c.mu.Unlock()
		if !may {
			fail(w, *hidden())
			return
		}
		// Small pages, so that the next one is always asked for. One set is
		// given whole, as Oracle does up to what is asked for.
		size := 2
		if r.URL.Query().Get("rtype") != "" {
			size, _ = strconv.Atoi(r.URL.Query().Get("limit"))
		}
		from, _ := strconv.Atoi(r.URL.Query().Get("page"))
		to := min(from+size, len(out))
		if to < len(out) {
			w.Header().Set("Opc-Next-Page", strconv.Itoa(to))
		}
		if strings.HasSuffix(pattern, "/records") {
			answer(w, 200, M{"items": out[from:to]})
			return
		}
		answer(w, 200, out[from:to])
	})
}

type operation struct {
	Operation, Domain, Rtype, Rdata, RrsetVersion string
	TTL                                           int
}

// patched makes every change asked for, or none. What is required is about the
// version of the whole set: Oracle refuses to look for one value.
func (c *Cloud) patched(name, kind string, asks []operation) (recordSet, *Failure) {
	now := recordSet{name: name, kind: kind}
	at := slices.IndexFunc(c.sets, func(s recordSet) bool { return s.name == name && s.kind == kind })
	if at >= 0 {
		now = c.sets[at]
		now.values = slices.Clone(now.values)
	}
	unmet := &Failure{409, "IncorrectState", "Precondition not met"}
	for _, a := range asks {
		switch {
		case a.Domain != name || a.Rtype != kind:
			return now, invalid("Every record has to be of the same name and type")
		case a.Operation == "REQUIRE" && (at < 0 || a.RrsetVersion != strconv.Itoa(now.version)), a.Operation == "PROHIBIT" && at >= 0:
			return now, unmet
		case a.Operation == "REMOVE":
			now.values = nil
		case a.Operation == "ADD":
			if (kind == "CNAME" || kind == "MX") && !strings.HasSuffix(a.Rdata, ".") {
				a.Rdata += "."
			}
			now.ttl, now.values = a.TTL, append(now.values, a.Rdata)
		}
	}
	for _, s := range c.sets {
		if s.name == name && s.kind != kind && len(now.values) > 0 && (s.kind == "CNAME" || kind == "CNAME") {
			return now, invalid("Cannot add " + kind + " record to '" + name + "' because that domain already has a " + s.kind + " record. A domain with a CNAME cannot have any other records.")
		}
	}
	c.next++
	now.version = c.next
	if at >= 0 {
		c.sets = slices.Delete(c.sets, at, at+1)
	}
	if len(now.values) > 0 {
		c.sets = append(c.sets, now)
	}
	return now, nil
}

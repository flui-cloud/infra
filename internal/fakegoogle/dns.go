package fakegoogle

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

// Zone is the public domain of the project. Hidden is one only its own
// networks see, and Twice one it holds two times.
const (
	Zone   = "example.test"
	Hidden = "inside.test"
	Twice  = "twice.test"
)

const dnsBase = "/dns/v1/projects/" + Project + "/managedZones"

var managed = []M{
	{"name": "main", "dnsName": Zone + ".", "visibility": "public"}, {"name": "inside", "dnsName": Hidden + ".", "visibility": "private"},
	{"name": "main-inside", "dnsName": Zone + ".", "visibility": "private"},
	{"name": "twice-1", "dnsName": Twice + ".", "visibility": "public"}, {"name": "twice-2", "dnsName": Twice + ".", "visibility": "public"},
}

type recordSet struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	TTL           int      `json:"ttl"`
	Values        []string `json:"rrdatas,omitempty"`
	RoutingPolicy M        `json:"routingPolicy,omitempty"`
}

func firstRecords() []recordSet {
	return []recordSet{
		{Name: Zone + ".", Type: "A", TTL: 300, Values: []string{"203.0.113.10", "203.0.113.11"}},
		{Name: Zone + ".", Type: "NS", TTL: 21600, Values: []string{"ns-cloud-a1.googledomains.com."}},
		{Name: "www." + Zone + ".", Type: "CNAME", TTL: 300, Values: []string{"example.test."}},
		{Name: "near." + Zone + ".", Type: "A", TTL: 60, RoutingPolicy: M{"wrr": M{"items": []M{{"weight": 1.0, "rrdatas": []string{"203.0.113.50"}}}}}},
	}
}

func (c *Cloud) domains() {
	c.mux.HandleFunc("GET "+dnsBase, func(w http.ResponseWriter, r *http.Request) {
		c.listed(w, r, "managedZones", func() []M {
			return slices.DeleteFunc(slices.Clone(managed), func(z M) bool { n := r.URL.Query().Get("dnsName"); return n != "" && n != z["dnsName"] })
		})
	})
	c.mux.HandleFunc("GET "+dnsBase+"/main/rrsets", func(w http.ResponseWriter, r *http.Request) {
		name, kind := r.URL.Query().Get("name"), r.URL.Query().Get("type")
		if kind != "" && name == "" {
			fail(w, *invalid("'type': it needs a name"))
			return
		}
		c.listed(w, r, "rrsets", func() []M {
			out := []M{}
			for _, s := range c.sets {
				if (name == "" || s.Name == name) && (kind == "" || s.Type == kind) {
					raw, one := []byte{}, M{}
					raw, _ = json.Marshal(s)
					_ = json.Unmarshal(raw, &one)
					out = append(out, one)
				}
			}
			return out
		})
	})
	c.mux.HandleFunc("POST "+dnsBase+"/main/changes", func(w http.ResponseWriter, r *http.Request) {
		var ask struct{ Additions, Deletions []recordSet }
		wrong := json.NewDecoder(r.Body).Decode(&ask)
		c.mu.Lock()
		failure := invalid("'change'")
		if wrong == nil {
			failure = c.swapped(ask.Deletions, ask.Additions)
		}
		if failure == nil {
			c.writes++
			c.Calls, c.Bodies = append(c.Calls, "change records"), append(c.Bodies, nil)
		}
		c.mu.Unlock()
		if failure != nil {
			fail(w, *failure)
			return
		}
		answer(w, 200, M{"id": "1", "status": "pending", "kind": "dns#change"})
	})
}

func (c *Cloud) listed(w http.ResponseWriter, r *http.Request, what string, all func() []M) {
	c.mu.Lock()
	found := all()
	denied := c.faults.Denied
	c.mu.Unlock()
	if denied != "" {
		fail(w, Failure{403, "forbidden", "The caller does not have '" + denied + "' permission"})
		return
	}
	if some, next, ok := paged(w, found, r.URL.Query()); ok {
		answer(w, 200, M{what: some, "nextPageToken": next})
	}
}

// swapped makes the whole change, or none of it.
func (c *Cloud) swapped(gone, added []recordSet) *Failure {
	sets := slices.Clone(c.sets)
	find := func(s recordSet) int {
		return slices.IndexFunc(sets, func(o recordSet) bool { return o.Name == s.Name && o.Type == s.Type })
	}
	for _, s := range gone {
		at := find(s)
		if at < 0 {
			return &Failure{404, "notFound", "The 'entity.change.deletions[0]' resource named '" + s.Name + " (" + s.Type + ")' does not exist."}
		}
		if sets[at].TTL != s.TTL || !slices.Equal(sets[at].Values, s.Values) {
			return &Failure{412, "conditionNotMet", "Precondition not met for 'entity.change.deletions[0]'"}
		}
		sets = slices.Delete(sets, at, at+1)
	}
	for _, s := range added {
		dotted := slices.Contains([]string{"CNAME", "NS", "MX", "SRV"}, s.Type)
		for _, v := range s.Values {
			if dotted && !strings.HasSuffix(v, ".") || s.Type == "TXT" && !strings.HasPrefix(v, `"`) {
				return invalid("'entity.change.additions[0].rrdata': '%s'", v)
			}
		}
		if !strings.HasSuffix(s.Name, "."+Zone+".") && s.Name != Zone+"." || len(s.Values) == 0 {
			return invalid("'entity.change.additions[0].name': '%s'", s.Name)
		}
		if find(s) >= 0 {
			return &Failure{409, "alreadyExists", "The resource 'entity.change.additions[0]' named '" + s.Name + " (" + s.Type + ")' already exists"}
		}
		if slices.ContainsFunc(sets, func(o recordSet) bool { return o.Name == s.Name && (o.Type == "CNAME" || s.Type == "CNAME") }) {
			return &Failure{400, "cnameResourceRecordSetConflict", "The resource record set 'entity.change.additions[0]' is invalid because the DNS name '" + s.Name + "' may have either one CNAME resource record set or resource record sets of other types, but not both."}
		}
		sets = append(sets, s)
	}
	c.sets = sets
	return nil
}

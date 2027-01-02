package fakevultr

import (
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// Zone is the domain of the account.
const Zone = "example.test"

func (c *Cloud) domains() {
	c.mux.HandleFunc("GET /v2/domains/{domain}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("domain") != Zone {
			fail(w, 404, "Invalid domain.")
			return
		}
		answer(w, 200, M{"domain": M{"domain": Zone, "dns_sec": "disabled"}})
	})
	c.list("GET /v2/domains", "domains", fixed([]M{{"domain": Zone, "dns_sec": "disabled"}}))
	c.list("GET /v2/domains/{domain}/records", "records", func(r *http.Request) ([]any, bool) {
		out := []any{}
		for _, t := range c.all("records") {
			out = append(out, kept(t))
		}
		return out, r.PathValue("domain") == Zone
	})
	c.change("POST /v2/domains/{domain}/records", "create record", func(r *http.Request, body M) (int, any) {
		if r.PathValue("domain") != Zone {
			return 404, "Invalid domain."
		}
		if why := c.refused(nil, body); why != "" {
			return 400, "Unable to add record: " + why
		}
		return 201, M{"record": kept(c.add("records", body))}
	})
	c.change("PATCH /v2/domains/{domain}/records/{id}", "change record", c.on("records", func(t *thing, body M) (int, any) {
		for _, k := range []string{"name", "type", "data", "ttl", "priority"} {
			if body[k] == nil {
				body[k] = t.f[k]
			}
		}
		if why := c.refused(t, body); why != "" {
			return 400, "Unable to update record: " + why
		}
		t.f = body
		return 204, nil
	}))
	c.change("DELETE /v2/domains/{domain}/records/{id}", "delete record", func(r *http.Request, _ M) (int, any) {
		if t := c.find("records", r.PathValue("id")); t != nil {
			return c.goes(t, nil)
		}
		return 404, "Record does not exist."
	})
	for _, r := range []M{{"type": "NS", "name": "", "data": "ns1.vultr.com"}, {"type": "NS", "name": "", "data": "ns2.vultr.com"},
		{"type": "A", "name": "", "data": "203.0.113.10"}, {"type": "A", "name": "", "data": "203.0.113.11"}, {"type": "CNAME", "name": "www", "data": Zone}} {
		r["ttl"] = 300.0
		c.add("records", r)
	}
}

// refused writes a record the way Vultr keeps it, and says why it does not.
func (c *Cloud) refused(own *thing, r M) string {
	name, kind, data, ttl := strings.ToLower(text(r["name"])), text(r["type"]), text(r["data"]), number(r["ttl"])
	if ttl == 0 {
		ttl = 300
	}
	switch kind {
	case "TXT":
		inside := strings.TrimSuffix(strings.TrimPrefix(data, `"`), `"`)
		if strings.Contains(inside, `"`) {
			return "Quotes may only appear at the beginning and end of the data"
		}
		data = `"` + inside + `"`
	case "MX", "SRV":
		if r["priority"] == nil {
			return "Priority should be set when type is MX or SRV."
		}
		data = strings.TrimSuffix(data, ".")
	case "CNAME", "NS":
		data = strings.TrimSuffix(data, ".")
	case "A", "AAAA":
		a, err := netip.ParseAddr(data)
		if err != nil {
			return "Invalid IP address"
		}
		data = a.String()
	}
	r["name"], r["data"], r["ttl"] = name, data, float64(max(ttl, 60))
	for _, t := range c.things {
		if t.kind != "records" || t == own || text(t.f["name"]) != name {
			continue
		}
		switch {
		case t.f["type"] == kind && t.f["data"] == data:
			return "Duplicate records are not allowed."
		case t.f["type"] == "CNAME" || kind == "CNAME":
			return "A CNAME record is not allowed to coexist with any other data."
		case t.f["type"] == kind && number(t.f["ttl"]) != number(r["ttl"]):
			return fmt.Sprintf("The new record's TTL (%v) must match the TTL of existing records (%v)", r["ttl"], t.f["ttl"])
		}
	}
	return ""
}

func kept(t *thing) M {
	out := M{"id": t.id, "priority": -1}
	for _, k := range []string{"type", "name", "data", "ttl", "priority"} {
		if t.f[k] != nil {
			out[k] = t.f[k]
		}
	}
	return out
}

var byName = []string{"regions", "domains"}

func named(kind string) bool { return slices.Contains(byName, kind) }

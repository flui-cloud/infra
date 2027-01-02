package fakeazure

import (
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Zone is the public domain of the subscription, in a resource group of its
// own. Hidden is one only its own networks see, and Twice one it holds two
// times.
const (
	Zone    = "example.test"
	Hidden  = "inside.test"
	Twice   = "twice.test"
	Domains = "domains"
)

var hosted = []struct{ group, name, kind string }{{Domains, Zone, "Public"}, {Domains, Hidden, "Private"}, {Domains, Twice, "Public"}, {"Other", Twice, "Public"}}

// recordSet is kept as the module sent it.
type recordSet struct {
	name, kind, etag string
	p                M
}

func addressed(all ...string) []any {
	out := []any{}
	for _, a := range all {
		out = append(out, M{"ipv4Address": a})
	}
	return out
}

func firstRecords() []*recordSet {
	return []*recordSet{
		{"@", "A", "e1", M{"TTL": 300.0, "ARecords": addressed("203.0.113.10", "203.0.113.11"), "metadata": M{"owner": "me"}}},
		{"@", "NS", "e2", M{"TTL": 172800.0, "NSRecords": []any{M{"nsdname": "ns1-01.azure-dns.com."}}}},
		{"@", "SOA", "e3", M{"TTL": 3600.0, "SOARecord": M{"host": "ns1-01.azure-dns.com."}}},
		{"www", "CNAME", "e4", M{"TTL": 300.0, "CNAMERecord": M{"cname": "example.test"}}},
		{"near", "A", "e5", M{"TTL": 60.0, "targetResource": M{"id": "/subscriptions/x/front"}}},
	}
}

func aboutDNS(path []string) bool { return slices.Contains(path, "dnszones") }

func zoned(group, name, kind string) M {
	return M{"id": "/subscriptions/" + Subscription + "/resourceGroups/" + group + "/providers/Microsoft.Network/dnszones/" + name, "name": name, "type": "Microsoft.Network/dnszones",
		"location": "global", "properties": M{"zoneType": kind}}
}

func (s *recordSet) view() M {
	return M{"id": "/x/" + s.name, "name": s.name, "type": "Microsoft.Network/dnszones/" + s.kind, "etag": s.etag, "properties": s.p}
}

func (c *Cloud) readDNS(w http.ResponseWriter, r *http.Request, path []string) {
	whole := path[0] == "providers"
	switch {
	case whole && slices.Contains(c.faults.Forbidden, "list domains"), slices.Contains(c.faults.Forbidden, "any domain"):
		fail(w, Failure{403, "AuthorizationFailed", "The client '" + Client + "' does not have authorization to perform action 'Microsoft.Network/dnszones/read'."})
	case whole || len(path) == 5:
		all := []M{}
		for _, z := range hosted {
			if whole || strings.EqualFold(z.group, path[1]) {
				all = append(all, zoned(z.group, z.name, z.kind))
			}
		}
		pages(w, r, all)
	case path[1] != Domains || path[5] != Zone:
		fail(w, Failure{404, "ParentResourceNotFound", "Can not perform requested operation on nested resource. Parent resource '" + path[5] + "' not found."})
	case len(path) == 7:
		all := []M{}
		for _, s := range c.sets {
			all = append(all, s.view())
		}
		pages(w, r, all)
	default:
		if s := c.set(path); s != nil {
			answer(w, 200, s.view())
			return
		}
		answer(w, 404, M{"code": "NotFound", "message": "The resource record '" + path[7] + "' does not exist in resource group '" + Domains + "'."})
	}
}

func (c *Cloud) set(path []string) *recordSet {
	for _, s := range c.sets {
		if s.name == path[7] && strings.EqualFold(s.kind, path[6]) {
			return s
		}
	}
	return nil
}

// writeDNS makes the change only when the set there is the one it was asked
// for. A removal of what is not there is fine.
func (c *Cloud) writeDNS(r *http.Request, path []string, body M) (int, any, *Failure) {
	if len(path) != 8 || path[1] != Domains || path[5] != Zone {
		return 0, nil, &Failure{404, "ParentResourceNotFound", "Parent resource not found."}
	}
	s := c.set(path)
	known, fresh := r.Header.Get("If-Match"), r.Header.Get("If-None-Match") == "*"
	if s != nil && (fresh || known != "" && known != s.etag) || s == nil && known != "" && r.Method == http.MethodPut {
		return 0, nil, &Failure{412, "PreconditionFailed", "The condition '" + known + "' in the If-Match header was not satisfied."}
	}
	if r.Method == http.MethodDelete {
		if s == nil {
			return 204, nil, nil
		}
		c.sets = slices.DeleteFunc(c.sets, func(o *recordSet) bool { return o == s })
		return 200, nil, nil
	}
	p, kind := fields(body["properties"]), strings.ToUpper(path[6])
	if failure := c.fits(p, path[7], kind); failure != nil {
		return 0, nil, failure
	}
	c.next++
	status := 200
	if s == nil {
		status, s = 201, &recordSet{name: path[7], kind: kind}
		c.sets = append(c.sets, s)
	}
	s.etag, s.p = "e"+strconv.Itoa(c.next), maps.Clone(p)
	return status, s.view(), nil
}

func (c *Cloud) fits(p M, name, kind string) *Failure {
	key := map[string]string{"A": "ARecords", "AAAA": "AAAARecords", "TXT": "TXTRecords", "MX": "MXRecords", "SRV": "SRVRecords", "NS": "NSRecords", "CAA": "caaRecords"}[kind]
	if number(p["TTL"]) < 1 || kind == "CNAME" && text(fields(p["CNAMERecord"])["cname"]) == "" || kind != "CNAME" && len(list(p[key])) == 0 {
		return invalid("BadRequest", "The record set is not complete: "+kind)
	}
	for _, one := range list(p["TXTRecords"]) {
		for _, part := range list(fields(one)["value"]) {
			if len(text(part)) > 255 {
				return invalid("BadRequest", "The TXT record string exceeds 255 characters.")
			}
		}
	}
	for _, s := range c.sets {
		if s.name == name && s.kind != kind && (s.kind == "CNAME" || kind == "CNAME") {
			return &Failure{409, "Conflict", "The record could not be created because a CNAME record with the same name already exists in this zone."}
		}
	}
	return nil
}

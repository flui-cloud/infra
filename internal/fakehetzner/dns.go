package fakehetzner

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// working is how long a change takes after it was accepted.
const working = 100 * time.Millisecond

// action is a change Hetzner accepted and makes later.
type action struct {
	id           int
	set          string
	due          time.Time
	done, failed bool
	apply        func()
}

type change struct {
	Name    string            `json:"name"`
	Type    string            `json:"type"`
	TTL     *int              `json:"ttl"`
	Labels  map[string]string `json:"labels"`
	Records []struct {
		Value string `json:"value"`
	} `json:"records"`
}

func (a *Account) finish() {
	for _, one := range a.actions {
		if !one.done && !time.Now().Before(one.due) {
			one.done = true
			if !one.failed {
				one.apply()
			}
		}
	}
}

func (one *action) said() M {
	out := M{"id": one.id, "command": "change_rrset", "status": "running", "progress": 0, "started": "2026-12-01T00:00:00Z", "finished": nil, "resources": []M{}, "error": nil}
	if one.done {
		out["status"], out["progress"], out["finished"] = "success", 100, "2026-12-01T00:00:01Z"
		if one.failed {
			out["status"], out["error"] = "error", M{"code": "action_failed", "message": "the change failed"}
		}
	}
	return out
}

func (a *Account) accept(set string, apply func()) M {
	a.Writes.Add(1)
	one := &action{id: len(a.actions) + 1, set: set, due: time.Now().Add(working), failed: a.FailActions, apply: apply}
	a.actions = append(a.actions, one)
	return one.said()
}

func say(w http.ResponseWriter, status int, body M) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (a *Account) find(id string) M {
	for _, one := range a.Lists["rrsets"] {
		if one["id"] == id {
			return one
		}
	}
	return nil
}

func values(set M) []string {
	out := []string{}
	records, _ := set["records"].([]M)
	for _, r := range records {
		out = append(out, r["value"].(string))
	}
	return out
}

func recordsOf(values []string) []M {
	out := []M{}
	for _, v := range values {
		out = append(out, M{"value": v})
	}
	return out
}

// acceptable is what Hetzner asks of the values of one set. It is strict where
// the documentation says nothing: a value added twice or removed while absent.
func acceptable(kind string, values []string) bool {
	seen := map[string]bool{}
	for _, v := range values {
		if seen[v] || v == "" || kind == "TXT" && (len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"') {
			return false
		}
		seen[v] = true
	}
	return len(values) > 0 && (kind != "CNAME" || len(values) == 1)
}

// dns answers the calls about one set of records and about actions.
func (a *Account) dns(w http.ResponseWriter, r *http.Request) bool {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if parts[0] == "actions" && r.Method == http.MethodGet {
		found := []M{}
		for _, one := range a.actions {
			if slices.Contains(r.URL.Query()["id"], strconv.Itoa(one.id)) {
				found = append(found, one.said())
			}
		}
		say(w, 200, M{"actions": found, "meta": M{"pagination": M{"page": 1, "per_page": 50, "next_page": nil, "last_page": 1, "total_entries": len(found)}}})
		return true
	}
	if parts[0] != "zones" || len(parts) < 3 || parts[2] != "rrsets" || len(parts) == 3 && r.Method == http.MethodGet {
		return false
	}
	if parts[1] != "6001" && parts[1] != "example.test" {
		fail(w, 404, "not_found")
		return true
	}
	var body change
	if r.Method != http.MethodGet {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fail(w, 422, "invalid_input")
			return true
		}
	}
	if len(parts) == 3 {
		a.createSet(w, body)
		return true
	}
	if len(parts) < 5 {
		fail(w, 404, "not_found")
		return true
	}
	id, verb := parts[3]+"/"+parts[4], ""
	if len(parts) == 7 {
		verb = parts[6]
	}
	set := a.find(id)
	switch {
	case r.Method == http.MethodGet && set != nil:
		say(w, 200, M{"rrset": set})
	case r.Method != http.MethodGet && a.busy(id):
		fail(w, 423, "locked")
	case set == nil && verb != "add_records":
		fail(w, 404, "not_found")
	case r.Method == http.MethodPut:
		a.Writes.Add(1)
		set["labels"] = labelled(body.Labels)
		say(w, 200, M{"rrset": set})
	case r.Method == http.MethodPost:
		a.act(w, id, verb, set, body)
	default:
		fail(w, 405, "method_not_allowed")
	}
	return true
}

func (a *Account) busy(set string) bool {
	return slices.ContainsFunc(a.actions, func(one *action) bool { return !one.done && one.set == set })
}

func labelled(l map[string]string) M {
	out := M{}
	for k, v := range maps.All(l) {
		out[k] = v
	}
	return out
}

func given(body change) []string {
	out := []string{}
	for _, r := range body.Records {
		out = append(out, r.Value)
	}
	return out
}

func (a *Account) put(name, kind string, ttl *int, labels map[string]string, values []string) M {
	set := M{"id": name + "/" + kind, "name": name, "type": kind, "ttl": nil, "labels": labelled(labels), "records": recordsOf(values)}
	if ttl != nil {
		set["ttl"] = *ttl
	}
	a.Lists["rrsets"] = append(a.Lists["rrsets"], set)
	return set
}

func (a *Account) createSet(w http.ResponseWriter, body change) {
	id, added := body.Name+"/"+body.Type, given(body)
	switch {
	case a.find(id) != nil:
		fail(w, 409, "uniqueness_error")
	case a.busy(id):
		fail(w, 423, "locked")
	case !acceptable(body.Type, added) || body.TTL != nil && *body.TTL < 60:
		fail(w, 422, "invalid_input")
	default:
		act := a.accept(id, func() { a.put(body.Name, body.Type, body.TTL, body.Labels, added) })
		say(w, 201, M{"rrset": M{"id": id, "name": body.Name, "type": body.Type, "ttl": body.TTL, "labels": labelled(body.Labels), "records": recordsOf(added)}, "action": act})
	}
}

func (a *Account) act(w http.ResponseWriter, id, verb string, set M, body change) {
	name, kind, _ := strings.Cut(id, "/")
	have, sent := values(set), given(body)
	var apply func()
	switch verb {
	case "add_records":
		ttl, timed := set["ttl"].(int)
		if acceptable(kind, append(slices.Clone(have), sent...)) && len(sent) > 0 && (set == nil || body.TTL == nil || !timed || ttl == *body.TTL) {
			apply = func() {
				if set == nil {
					a.put(name, kind, body.TTL, nil, sent)
					return
				}
				set["records"] = recordsOf(append(have, sent...))
			}
		}
	case "remove_records":
		if len(sent) > 0 && !slices.ContainsFunc(sent, func(v string) bool { return !slices.Contains(have, v) }) {
			apply = func() {
				left := slices.DeleteFunc(have, func(v string) bool { return slices.Contains(sent, v) })
				set["records"] = recordsOf(left)
				if len(left) == 0 {
					a.Lists["rrsets"] = slices.DeleteFunc(a.Lists["rrsets"], func(one M) bool { return one["id"] == id })
				}
			}
		}
	case "set_records":
		if acceptable(kind, sent) {
			apply = func() { set["records"] = recordsOf(sent) }
		}
	case "change_ttl":
		if body.TTL != nil && *body.TTL >= 60 {
			apply = func() { set["ttl"] = *body.TTL }
		}
	}
	if apply == nil {
		fail(w, 422, "invalid_input")
		return
	}
	say(w, 201, M{"action": a.accept(id, apply)})
}

package fakeazure

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func fail(w http.ResponseWriter, f Failure) {
	answer(w, f.Status, M{"error": M{"code": f.Code, "message": f.Message}})
}

func invalid(code, message string) *Failure { return &Failure{400, code, message} }

func absent(kind, name string) *Failure {
	return &Failure{404, "ResourceNotFound", "The Resource '" + written[kind] + "/" + name + "' under resource group '" + group + "' was not found."}
}

func busy(t *thing) *Failure {
	return &Failure{409, "AnotherOperationInProgress", "Another operation on this or dependent resource is in progress: " + text(t.f["id"])}
}

const token = "a-token-for-the-tests"

// signIn is the other service, the one that gives the tokens.
func (c *Cloud) signIn(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	refuse := func(code, words string) {
		answer(w, 401, M{"error": code, "error_description": words + " Trace ID: 0000"})
	}
	switch {
	case r.URL.Path != "/"+Tenant+"/oauth2/v2.0/token":
		answer(w, 400, M{"error": "invalid_request", "error_description": "AADSTS90002: Tenant not found."})
	case r.PostForm.Get("client_id") != Client:
		answer(w, 400, M{"error": "unauthorized_client", "error_description": "AADSTS700016: Application with identifier was not found."})
	case strings.HasPrefix(r.PostForm.Get("client_secret"), "old"):
		refuse("invalid_client", "AADSTS7000222: The provided client secret keys are expired.")
	case r.PostForm.Get("client_secret") != Secret:
		refuse("invalid_client", "AADSTS7000215: Invalid client secret provided.")
	case r.PostForm.Get("scope") != "https://management.azure.com/.default" || r.PostForm.Get("grant_type") != "client_credentials":
		refuse("invalid_scope", "AADSTS1002012: The provided value for scope is not valid.")
	default:
		answer(w, 200, M{"token_type": "Bearer", "expires_in": 3599, "access_token": token})
	}
}

func (c *Cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.Split(strings.Trim(strings.ToLower(r.URL.Path), "/"), "/")
	switch {
	case strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token"):
		c.signIn(w, r)
		return
	case strings.HasPrefix(r.URL.Path, "/api/retail/prices"):
		c.prices(w, r)
		return
	case r.Header.Get("Authorization") != "Bearer "+token:
		fail(w, Failure{401, "InvalidAuthenticationToken", "The access token is invalid."})
		return
	case r.URL.Query().Get("api-version") == "":
		fail(w, Failure{400, "MissingApiVersionParameter", "The api-version query parameter is required."})
		return
	case len(path) < 2 || path[1] != Subscription:
		fail(w, Failure{404, "SubscriptionNotFound", "The subscription could not be found."})
		return
	}
	body := M{}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	c.mu.Lock()
	c.tick()
	if r.Method == http.MethodGet {
		defer c.mu.Unlock()
		c.read(w, r, path[2:])
		return
	}
	c.change(w, r, path[2:], body)
}

// change does a write under the lock, unless a fault is due. In Calls it is
// the method and the kind of thing, or the action.
func (c *Cloud) change(w http.ResponseWriter, r *http.Request, path []string, body M) {
	name := strings.ToLower(r.Method) + " " + kindIn(path)
	status, out, failure := 0, any(nil), (*Failure)(nil)
	if slices.Contains(c.faults.Forbidden, name) {
		failure = &Failure{403, "AuthorizationFailed", "The client '" + Client + "' does not have authorization to perform action over scope '/subscriptions/" + Subscription + "'."}
	} else if waiting := c.faults.Refused[name]; len(waiting) > 0 {
		c.faults.Refused[name], failure = waiting[1:], &waiting[0]
	} else {
		status, out, failure = c.write(r, path, body)
	}
	if failure != nil {
		c.mu.Unlock()
		if aboutDNS(path) && failure.Code != "AuthorizationFailed" && failure.Code != "ParentResourceNotFound" {
			answer(w, failure.Status, M{"code": failure.Code, "message": failure.Message})
			return
		}
		fail(w, *failure)
		return
	}
	c.Calls, c.Bodies = append(c.Calls, name), append(c.Bodies, body)
	c.writes++
	hang, broken := c.writes == c.faults.HangAtWrite, c.writes == c.faults.FailAtWrite
	said, _ := json.Marshal(out)
	c.mu.Unlock()
	switch {
	case hang:
		<-r.Context().Done()
	case broken:
		fail(w, Failure{503, "ServiceUnavailable", "The service is unavailable."})
	default:
		if status != http.StatusOK {
			w.Header().Set("Azure-AsyncOperation", "http://"+r.Host+"/subscriptions/"+Subscription+"/operations/1?api-version=1")
		}
		if out == nil {
			answer(w, status, nil)
			return
		}
		answer(w, status, json.RawMessage(said))
	}
}

// kindIn is what a path is about.
func kindIn(path []string) string {
	switch {
	case len(path) == 2 && path[0] == "resourcegroups":
		return "group"
	case len(path) == 3 && path[2] == "register":
		return "service"
	case len(path) == 3:
		return path[2]
	case len(path) == 7:
		return path[6]
	case len(path) > 7:
		return path[6]
	case len(path) == 6:
		return last(written[path[3]+"/"+path[4]])
	}
	return strings.Join(path, "/")
}

func (c *Cloud) write(r *http.Request, path []string, body M) (int, any, *Failure) {
	switch {
	case aboutDNS(path):
		return c.writeDNS(r, path, body)
	case kindIn(path) == "group" && r.Method == http.MethodPut:
		if text(body["location"]) == "" {
			return 0, nil, invalid("LocationRequired", "The location property is required for this definition.")
		}
		c.there = true
		return 200, c.groupBody(), nil
	case kindIn(path) == "service":
		if _, on := c.on[path[1]]; !on {
			c.on[path[1]] = time.Now()
		}
		return 200, M{"namespace": path[1], "registrationState": "Registering"}, nil
	case len(path) < 6 || path[0] != "resourcegroups" || path[2] != "providers":
		return 0, nil, &Failure{404, "InvalidResourceType", "The resource type could not be found."}
	case !c.there || path[1] != group:
		return 0, nil, &Failure{404, "ResourceGroupNotFound", "Resource group '" + path[1] + "' could not be found."}
	}
	if at, on := c.on[path[3]]; !on || time.Since(at) < c.faults.Ready {
		return 0, nil, &Failure{409, "MissingSubscriptionRegistration", "The subscription is not registered to use namespace '" + path[3] + "'."}
	}
	kind, name := path[3]+"/"+path[4], path[5]
	t := c.named(kind, name)
	if r.Method != http.MethodPut || len(path) > 6 {
		switch {
		case r.Method == http.MethodDelete && len(path) == 6 && (t == nil || !c.shown(t)):
			return 204, nil, nil
		case t == nil || !c.shown(t):
			return 0, nil, absent(kind, name)
		case t.then != nil:
			return 0, nil, busy(t)
		}
	}
	if len(path) > 6 {
		return c.inside(t, r.Method, path[6:], body)
	}
	switch r.Method {
	case http.MethodPut:
		return c.put(kind, name, t, body, r.Header.Get("If-None-Match") == "*")
	case http.MethodPatch:
		return c.patch(t, body)
	case http.MethodDelete:
		return c.remove(t)
	}
	return 0, nil, &Failure{405, "MethodNotAllowed", "Not allowed."}
}

func (c *Cloud) groupBody() M {
	return M{"id": "/subscriptions/" + Subscription + "/resourceGroups/" + group, "name": group, "location": Region, "properties": M{"provisioningState": "Succeeded"}}
}

func (c *Cloud) read(w http.ResponseWriter, r *http.Request, path []string) {
	if aboutDNS(path) {
		c.readDNS(w, r, path)
		return
	}
	if slices.Contains(c.faults.Forbidden, "get "+kindIn(path)) || slices.Contains(c.faults.Forbidden, "get") {
		fail(w, Failure{403, "AuthorizationFailed", "The client does not have authorization to perform action."})
		return
	}
	switch {
	case len(path) == 0:
		c.about(w)
		return
	case path[0] == "locations":
		answer(w, 200, M{"value": locations()})
		return
	case path[0] == "providers" && len(path) == 2:
		state := "NotRegistered"
		if at, on := c.on[path[1]]; on {
			if state = "Registered"; time.Since(at) < c.faults.Ready {
				state = "Registering"
			}
		}
		answer(w, 200, M{"namespace": path[1], "registrationState": state})
		return
	case path[len(path)-1] == "usages":
		if path[3] == "ukwest" {
			fail(w, Failure{400, "NoRegisteredProviderFound", "No registered resource provider found for location 'ukwest'."})
			return
		}
		pages(w, r, c.usages())
		return
	case path[len(path)-1] == "skus":
		region := strings.Trim(strings.TrimPrefix(r.URL.Query().Get("$filter"), "location eq "), "'")
		pages(w, r, skus(region))
		return
	case !c.there || len(path) > 1 && path[1] != group:
		fail(w, Failure{404, "ResourceGroupNotFound", "Resource group '" + path[1] + "' could not be found."})
		return
	case len(path) == 2:
		answer(w, 200, c.groupBody())
		return
	case len(path) == 5:
		all := []M{}
		for _, t := range c.things {
			if t.kind == path[3]+"/"+path[4] && c.shown(t) {
				all = append(all, plain(t, false))
			}
		}
		pages(w, r, all)
		return
	case len(path) == 6:
		if t := c.named(path[3]+"/"+path[4], path[5]); t != nil && c.shown(t) {
			answer(w, 200, plain(t, strings.EqualFold(r.URL.Query().Get("$expand"), "instanceView")))
			return
		}
		fail(w, *absent(path[3]+"/"+path[4], path[5]))
		return
	}
	fail(w, Failure{404, "InvalidResourceType", "The resource type could not be found."})
}

// plain leaves out what Azure shows of a server only when asked, and what it
// never shows again.
func plain(t *thing, whole bool) M {
	raw, _ := json.Marshal(t.f)
	out := M{}
	_ = json.Unmarshal(raw, &out)
	p := fields(out["properties"])
	if !whole {
		delete(p, "instanceView")
	}
	delete(fields(p["osProfile"]), "customData")
	return out
}

// pages answers a list a little at a time.
func pages(w http.ResponseWriter, r *http.Request, all []M) {
	from, _ := strconv.Atoi(r.URL.Query().Get("$skiptoken"))
	to := min(from+page, len(all))
	out := M{"value": append([]M{}, all[min(from, len(all)):to]...)}
	if to < len(all) {
		q := r.URL.Query()
		q.Set("$skiptoken", strconv.Itoa(to))
		out["nextLink"] = (&url.URL{Scheme: "http", Host: r.Host, Path: r.URL.Path, RawQuery: q.Encode()}).String()
	}
	answer(w, 200, out)
}

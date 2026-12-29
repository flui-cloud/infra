package fakeproxmox

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json;charset=UTF-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func fail(w http.ResponseWriter, f Failure, wrong map[string]string) {
	out := M{"data": nil, "message": f.Message}
	if len(wrong) > 0 {
		out["errors"] = wrong
	}
	answer(w, f.Status, out)
}

// route finds the call in the description, and what stands in its path.
func (c *Cloud) route(method, path string) (string, call, url.Values) {
	pieces := strings.Split(path, "/")
	for name, one := range c.schema {
		verb, form, _ := strings.Cut(name, " ")
		wanted := strings.Split(form, "/")
		if verb != method || len(wanted) != len(pieces) {
			continue
		}
		in, fits := url.Values{}, true
		for i, w := range wanted {
			if strings.HasPrefix(w, "{") {
				in.Set(strings.Trim(w, "{}"), pieces[i])
			} else if w != pieces[i] {
				fits = false
			}
		}
		if fits {
			return name, one, in
		}
	}
	return "", call{}, nil
}

func (c *Cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, api := strings.CutPrefix(r.URL.Path, "/api2/json")
	if !api {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Authorization") != "PVEAPIToken="+TokenID+"="+Secret {
		fail(w, Failure{401, "invalid token value!"}, nil)
		return
	}
	name, what, in := c.route(r.Method, path)
	if name == "" {
		fail(w, Failure{501, "Method '" + r.Method + " " + path + "' not implemented"}, nil)
		return
	}
	if err := r.ParseForm(); err != nil {
		fail(w, Failure{400, err.Error()}, nil)
		return
	}
	sent := maps.Clone(in)
	for k, v := range r.Form {
		if in.Has(k) {
			fail(w, Failure{400, "duplicate parameter (already defined in URI) with conflicting values!"}, nil)
			return
		}
		sent[k] = v
	}
	if wrong := what.takes(sent); len(wrong) > 0 {
		fail(w, Failure{400, "Parameter verification failed."}, wrong)
		return
	}
	c.mu.Lock()
	c.tick()
	if off := c.faults.Off; off != "" && sent.Get("node") == off {
		c.mu.Unlock()
		fail(w, Failure{595, "No route to host"}, nil)
		return
	}
	if r.Method == http.MethodGet {
		out, failure := c.read(name, sent)
		c.mu.Unlock()
		if failure != nil {
			fail(w, *failure, nil)
			return
		}
		given(w, what, out)
		return
	}
	c.change(w, r, name, what, sent)
}

// given answers what the description allows, and nothing else.
func given(w http.ResponseWriter, what call, out any) {
	raw, _ := json.Marshal(out)
	var plain any
	_ = json.Unmarshal(raw, &plain)
	if why := what.Returns.strays("answer", plain); why != "" {
		fail(w, Failure{500, "the simulator is wrong: " + why}, nil)
		return
	}
	answer(w, http.StatusOK, M{"data": out})
}

// short is a call without the places in its path.
func short(name string) string {
	verb, path, _ := strings.Cut(name, " ")
	kept := []string{strings.ToLower(verb)}
	for _, piece := range strings.Split(strings.Trim(path, "/"), "/") {
		if !strings.HasPrefix(piece, "{") && piece != "nodes" {
			kept = append(kept, piece)
		}
	}
	return strings.Join(kept, " ")
}

func (c *Cloud) change(w http.ResponseWriter, r *http.Request, name string, what call, sent url.Values) {
	call := short(name)
	var out any
	var failure *Failure
	if lacks := c.lacks(call); lacks != "" {
		failure = &Failure{403, "Permission check failed (" + lacks + ")"}
	} else if waiting := c.faults.Refused[call]; len(waiting) > 0 {
		c.faults.Refused[call], failure = waiting[1:], &waiting[0]
	} else {
		out, failure = c.write(call, sent)
	}
	if failure != nil {
		c.mu.Unlock()
		fail(w, *failure, nil)
		return
	}
	body := M{}
	for k := range sent {
		body[k] = sent.Get(k)
	}
	c.Calls, c.Bodies = append(c.Calls, call), append(c.Bodies, body)
	c.writes++
	hang, broken := c.writes == c.faults.HangAtWrite, c.writes == c.faults.FailAtWrite
	c.mu.Unlock()
	switch {
	case hang:
		<-r.Context().Done()
	case broken:
		fail(w, Failure{596, "Connection timed out"}, nil)
	default:
		given(w, what, out)
	}
}

// rights are what a role for Flui has, by place.
var rights = map[string][]string{
	"/vms":                    {"VM.Allocate", "VM.Audit", "VM.Config.CDROM", "VM.Config.CPU", "VM.Config.Cloudinit", "VM.Config.Disk", "VM.Config.HWType", "VM.Config.Memory", "VM.Config.Network", "VM.Config.Options", "VM.PowerMgmt"},
	"/storage":                {"Datastore.Audit", "Datastore.AllocateSpace", "Datastore.AllocateTemplate"},
	"/nodes":                  {"Sys.Audit", "Sys.AccessNetwork"},
	"/sdn/zones/localnetwork": {"SDN.Use"},
}

var asks = map[string][2]string{
	"post qemu": {"/vms/101", "VM.Allocate"}, "delete qemu": {"/vms/101", "VM.Allocate"}, "put qemu resize": {"/vms/101", "VM.Config.Disk"},
	"post storage download-url": {"/nodes/pve1", "Sys.AccessNetwork"}, "post qemu status start": {"/vms/101", "VM.PowerMgmt"},
}

func (c *Cloud) lacks(call string) string {
	if one := asks[call]; slices.Contains(c.faults.Lacking, one[1]) {
		return one[0] + ", " + one[1]
	}
	return ""
}

func (c *Cloud) permissions(path string) any {
	out := M{}
	for _, one := range rights[path] {
		if !slices.Contains(c.faults.Lacking, one) {
			out[one] = 1
		}
	}
	return M{path: out}
}

func missing(vmid any, node string) *Failure {
	return &Failure{500, fmt.Sprintf("Configuration file 'nodes/%s/qemu-server/%v.conf' does not exist", node, vmid)}
}

package fakegoogle

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const base = "/compute/v1/projects/" + Project + "/"

var regions = map[string][]string{"europe-west4": {"a", "b", "c", "ai1a"}, "europe-west8": {"a", "b", "c"}}

// types are where each machine can be had.
var types = []struct {
	name   string
	cpus   int
	mb     int
	shared bool
	arm    bool
	zones  []string
}{
	{"e2-micro", 2, 1024, true, false, []string{"europe-west4-a", "europe-west4-b", "europe-west4-c", "europe-west8-a"}},
	{"e2-medium", 2, 4096, true, false, []string{"europe-west4-a", "europe-west4-b", "europe-west4-c", "europe-west8-a"}},
	{"n4-standard-2", 2, 8192, false, false, []string{"europe-west4-b"}},
	{"c4a-standard-1", 1, 4096, false, true, []string{"europe-west4-a", "europe-west4-b"}},
	{"a2-highgpu-1g", 12, 87040, false, false, []string{"europe-west4-a"}},
	{"c3-standard-4-lssd", 4, 16384, false, false, []string{"europe-west4-a"}},
}

func (c *Cloud) reading() {
	c.get("", func(*http.Request) (M, bool) {
		return M{"id": strconv.Itoa(ProjectNumber), "name": Project, "quotas": []M{{"metric": "CPUS_ALL_REGIONS", "limit": 12.0, "usage": 2.0}}}, true
	})
	c.pages("regions", func(*http.Request) []M {
		out := []M{}
		for name, letters := range regions {
			zones := []string{}
			for _, l := range letters {
				zones = append(zones, front+"zones/"+name+"-"+l)
			}
			out = append(out, M{"id": "1", "name": name, "status": "UP", "zones": zones, "quotas": []M{{"metric": "CPUS", "limit": 8.0, "usage": 2.0}}})
		}
		return byName(out)
	})
	c.pages("zones/{zone}/machineTypes", func(r *http.Request) []M {
		out := []M{}
		for i, t := range types {
			if slices.Contains(t.zones, r.PathValue("zone")) {
				out = append(out, typed(i))
			}
		}
		return out
	})
	c.get("zones/{zone}/machineTypes/{name}", func(r *http.Request) (M, bool) {
		for i, t := range types {
			if t.name == r.PathValue("name") && slices.Contains(t.zones, r.PathValue("zone")) {
				return typed(i), true
			}
		}
		return nil, false
	})
	c.mux.HandleFunc("GET /compute/v1/projects/ubuntu-os-cloud/global/images/family/{family}", func(w http.ResponseWriter, r *http.Request) {
		family := r.PathValue("family")
		if !slices.Contains([]string{"ubuntu-2404-lts-amd64", "ubuntu-2404-lts-arm64", "ubuntu-2204-lts", "ubuntu-2204-lts-arm64"}, family) {
			fail(w, *notFound("global/images/family/" + family))
			return
		}
		answer(w, 200, M{"id": "77", "name": family + "-v20261201", "diskSizeGb": "10", "selfLink": "https://www.googleapis.com/compute/v1/projects/ubuntu-os-cloud/global/images/" + family + "-v20261201"})
	})
	for _, kind := range []string{"instances", "disks"} {
		c.one("zones/{zone}/"+kind, kind)
	}
	for _, kind := range []string{"addresses", "subnetworks"} {
		c.one("regions/{region}/"+kind, kind)
	}
	for _, kind := range []string{"networks", "firewalls"} {
		c.one("global/"+kind, kind)
		c.pages("global/"+kind, func(*http.Request) []M { return c.all(kind) })
	}
	for _, kind := range []string{"instances", "disks", "addresses", "subnetworks"} {
		c.aggregated(kind)
	}
	for _, where := range []string{"zones/{zone}", "regions/{region}", "global"} {
		c.get(where+"/operations/{name}", func(r *http.Request) (M, bool) {
			for _, j := range c.jobs {
				if j.name == r.PathValue("name") && j.where == whereOf(r) {
					return c.told(j), true
				}
			}
			return nil, false
		})
	}
	c.get("zones/{zone}/instances/{name}/serialPort", func(r *http.Request) (M, bool) {
		return M{"contents": "one\r\ntwo\nthree\n"}, c.find("instances", whereOf(r), r.PathValue("name")) != nil
	})
	c.mux.HandleFunc("GET /v1/services/6F81-5844-456A/skus", c.skus)
}

func typed(i int) M {
	t := types[i]
	arch := "X86_64"
	if t.arm {
		arch = "ARM64"
	}
	return M{"id": strconv.Itoa(i + 1), "name": t.name, "guestCpus": t.cpus, "memoryMb": t.mb, "isSharedCpu": t.shared, "architecture": arch}
}

func byName(all []M) []M {
	slices.SortFunc(all, func(x, y M) int { return strings.Compare(text(x["name"]), text(y["name"])) })
	return all
}

func (c *Cloud) get(path string, do func(r *http.Request) (M, bool)) {
	c.mux.HandleFunc("GET "+strings.TrimSuffix(base+path, "/"), func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		out, there := do(r)
		c.mu.Unlock()
		if !there {
			fail(w, *notFound(strings.TrimPrefix(r.URL.Path, base)))
			return
		}
		answer(w, 200, out)
	})
}

func (c *Cloud) one(path, kind string) {
	c.get(path+"/{name}", func(r *http.Request) (M, bool) {
		t := c.find(kind, whereOf(r), r.PathValue("name"))
		if t == nil {
			return nil, false
		}
		return c.view(t), true
	})
}

func (c *Cloud) all(kind string) []M {
	out := []M{}
	for _, t := range c.things {
		if t.kind == kind && c.shown(t) {
			out = append(out, c.view(t))
		}
	}
	return out
}

// paged is a part of a list and the word that asks for the next one.
func paged(w http.ResponseWriter, all []M, q url.Values) ([]M, string, bool) {
	keep, err := chosen(q.Get("filter"))
	if err != nil {
		fail(w, Failure{400, "invalid", err.Error()})
		return nil, "", false
	}
	all = slices.DeleteFunc(all, func(v M) bool { return !keep(v) })
	from, _ := strconv.Atoi(strings.TrimPrefix(q.Get("pageToken"), "from-"))
	from = min(from, len(all))
	to, next := min(from+page, len(all)), ""
	if to < len(all) {
		next = "from-" + strconv.Itoa(to)
	}
	return all[from:to], next, true
}

func (c *Cloud) pages(path string, all func(r *http.Request) []M) {
	c.mux.HandleFunc("GET "+base+path, func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		found := all(r)
		c.mu.Unlock()
		if some, next, ok := paged(w, found, r.URL.Query()); ok {
			answer(w, 200, M{"items": some, "nextPageToken": next})
		}
	})
}

// aggregated answers by zone or by region, with a warning where there is
// nothing.
func (c *Cloud) aggregated(kind string) {
	c.mux.HandleFunc("GET "+base+"aggregated/"+kind, func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		found, unreached := c.all(kind), c.faults.Unreached
		c.mu.Unlock()
		some, next, ok := paged(w, found, r.URL.Query())
		if !ok {
			return
		}
		items := M{"zones/europe-west8-c": M{"warning": M{"code": "NO_RESULTS_ON_PAGE", "message": "There are no results."}}}
		for _, v := range some {
			_, where, _ := strings.Cut(text(v["selfLink"]), Project+"/")
			where, _, _ = strings.Cut(where, "/"+kind+"/")
			had, _ := items[where].(M)
			before, _ := had[kind].([]M)
			items[where] = M{kind: append(before, v)}
		}
		out := M{"items": items, "nextPageToken": next}
		if unreached != "" {
			out["unreachables"] = []string{front + "zones/" + unreached}
		}
		answer(w, 200, out)
	})
}

func (c *Cloud) users(t *thing) []string {
	out := []string{}
	for _, s := range c.things {
		if s.kind != "instances" {
			continue
		}
		for _, d := range list(s.f["disks"]) {
			if text(fields(d)["source"]) == t.link() {
				out = append(out, s.link())
			}
		}
		if ip := text(t.f["address"]); ip != "" && ip == address(s) {
			out = append(out, s.link())
		}
	}
	return out
}

func nic(s *thing) M {
	nics := list(s.f["networkInterfaces"])
	if len(nics) == 0 {
		return M{}
	}
	return fields(nics[0])
}

func address(s *thing) string {
	ways := list(nic(s)["accessConfigs"])
	if len(ways) == 0 {
		return ""
	}
	return text(fields(ways[0])["natIP"])
}

func (c *Cloud) view(t *thing) M {
	out := M{"id": strconv.FormatUint(t.id, 10), "name": t.name, "selfLink": t.link(), "creationTimestamp": t.made.Format("2006-01-02T15:04:05.000-07:00")}
	for k, v := range t.f {
		if k != "" {
			out[k] = v
		}
	}
	switch kind, place, _ := strings.Cut(t.where, "/"); kind {
	case "zones":
		out["zone"] = front + "zones/" + place
	case "regions":
		out["region"] = front + "regions/" + place
	}
	switch t.kind {
	case "disks", "addresses":
		if users := c.users(t); len(users) > 0 {
			out["users"] = users
		}
	case "instances":
		if text(t.f["status"]) == "RUNNING" && !c.ready(t) {
			out["status"] = "STAGING"
		}
	}
	return out
}

func (c *Cloud) skus(w http.ResponseWriter, r *http.Request) {
	sku := func(description, usage string, nanos int, regions ...string) M {
		return M{"description": description, "category": M{"usageType": usage}, "serviceRegions": regions, "pricingInfo": []M{{"pricingExpression": M{"tieredRates": []M{
			{"startUsageAmount": 0, "unitPrice": M{"currencyCode": "USD", "units": "0", "nanos": nanos}}}}}}}
	}
	free := sku("External IP Charge on a Standard VM", "OnDemand", 0, "global")
	expression := free["pricingInfo"].([]M)[0]["pricingExpression"].(M)
	expression["tieredRates"] = append(expression["tieredRates"].([]M), M{"startUsageAmount": 744, "unitPrice": M{"currencyCode": "USD", "units": "0", "nanos": 5000000}})
	all := []M{
		sku("E2 Instance Core running in Netherlands", "OnDemand", 24012000, "europe-west4"), sku("E2 Instance Ram running in Netherlands", "OnDemand", 3218000, "europe-west4"),
		sku("Spot Preemptible E2 Instance Core running in Netherlands", "Preemptible", 7000000, "europe-west4"),
		sku("E2 Instance Core running in Milan", "OnDemand", 25310000, "europe-west8"), sku("E2 Instance Ram running in Milan", "OnDemand", 3391000, "europe-west8"),
		sku("C4A Arm Instance Core running in Netherlands", "OnDemand", 35000000, "europe-west4"), sku("C4A Arm Instance Ram running in Netherlands", "OnDemand", 4000000, "europe-west4"),
		// Said twice in two ways: nobody can tell which one is right.
		sku("N4 Instance Core running in Netherlands", "OnDemand", 35000000, "europe-west4"), sku("N4 Instance Core running in Netherlands", "OnDemand", 36000000, "europe-west4"),
		sku("N4 Instance Ram running in Netherlands", "OnDemand", 4000000, "europe-west4"),
		sku("Balanced PD Capacity in Netherlands", "OnDemand", 110000000, "europe-west4"), free,
	}
	if r.URL.Query().Get("currencyCode") == "USD" {
		time.Sleep(5 * time.Millisecond)
	}
	if some, next, ok := paged(w, all, r.URL.Query()); ok {
		answer(w, 200, M{"skus": some, "nextPageToken": next})
	}
}

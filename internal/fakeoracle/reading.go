package fakeoracle

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

var zones = map[string]int{Region: 3, Second: 1}

func zoneNames(region string) []string {
	out := []string{}
	for n := range zones[region] {
		out = append(out, prefix+strings.ToUpper(region)+"-AD-"+strconv.Itoa(n+1))
	}
	return out
}

// shapes are the machines there are, and only is where the last of them is.
var shapes = []string{"VM.Standard.A1.Flex", "VM.Standard.E4.Flex", "VM.Standard3.Flex", "BM.Standard.E4.128", "VM.Standard.E5.Flex"}

func offered(zone, shape string) bool {
	return slices.Contains(shapes, shape) && (shape != "VM.Standard.E5.Flex" || strings.HasSuffix(zone, "FRANKFURT-1-AD-2"))
}

// room is the report on what there is a place for. It is about the whole
// account, whatever part of it the user works in.
func (c *Cloud) room(w http.ResponseWriter, r *http.Request) {
	body := M{}
	_ = json.NewDecoder(r.Body).Decode(&body)
	c.mu.Lock()
	defer c.mu.Unlock()
	zone, asked := text(body["availabilityDomain"]), list(body["shapeAvailabilities"])
	if c.faults.Blind || c.faults.NoRoom || text(body["compartmentId"]) != Tenancy || !slices.Contains(zoneNames(r.PathValue("region")), zone) || len(asked) == 0 {
		fail(w, *hidden())
		return
	}
	if len(asked) > 10 {
		fail(w, *invalid("Number of input shapes/shapesConfigs allowed exceeded"))
		return
	}
	out := []M{}
	for _, one := range asked {
		has, _ := one.(M)
		status := "AVAILABLE"
		switch {
		case !offered(zone, text(has["instanceShape"])):
			status = "HARDWARE_NOT_SUPPORTED"
		case slices.Contains(c.faults.Full, zone[len(zone)-1:]):
			status = "OUT_OF_HOST_CAPACITY"
		}
		out = append(out, M{"instanceShape": has["instanceShape"], "instanceShapeConfig": has["instanceShapeConfig"], "availabilityStatus": status})
	}
	answer(w, 200, M{"compartmentId": Tenancy, "availabilityDomain": zone, "shapeAvailabilities": out, "timeCreated": "2026-12-01T00:00:00Z"})
}

func (c *Cloud) prices(w http.ResponseWriter) {
	c.mu.Lock()
	off := c.faults.NoPrices
	c.mu.Unlock()
	if off {
		answer(w, 503, M{})
		return
	}
	items := []M{}
	add := func(part string, steps ...M) {
		for _, s := range steps {
			s["model"] = "PAY_AS_YOU_GO"
		}
		items = append(items, M{"partNumber": part, "currencyCodeLocalizations": []M{{"currencyCode": "EUR", "prices": steps}}})
	}
	add("B93297", M{"value": 0, "rangeMin": 0, "rangeMax": 3000}, M{"value": 0.0093, "rangeMin": 3000, "rangeMax": 999999999999999})
	add("B93298", M{"value": 0.001395, "rangeMin": 18000, "rangeMax": 999999999999999}, M{"value": 0, "rangeMin": 0, "rangeMax": 18000})
	add("B93113", M{"value": 0.02325})
	add("B93114", M{"value": 0.001395})
	add("B97384", M{"value": 0.0279})
	add("B97385", M{"value": 0.00186})
	add("B91961", M{"value": 0.023715})
	add("B91962", M{"value": 0.001581})
	add("B88327", M{"value": 0, "rangeMin": 0, "rangeMax": 10240}, M{"value": 0.007905, "rangeMin": 10240, "rangeMax": 999999999999999})
	answer(w, 200, M{"lastUpdated": "2026-12-01", "items": items})
}

// pages answers a list a little at a time.
func pages(w http.ResponseWriter, r *http.Request, all []M) {
	from, _ := strconv.Atoi(r.URL.Query().Get("page"))
	to := min(from+page, len(all))
	if to < len(all) {
		w.Header().Set("Opc-Next-Page", strconv.Itoa(to))
	}
	answer(w, 200, append([]M{}, all[min(from, len(all)):to]...))
}

func (c *Cloud) read(path string, do func(region string, r *http.Request) ([]M, *Failure)) {
	c.mux.HandleFunc("GET "+base+path, func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.faults.Blind && !strings.HasPrefix(path, "availability") && !strings.HasPrefix(path, "tenancies") {
			fail(w, *hidden())
			return
		}
		all, refused := do(r.PathValue("region"), r)
		if refused != nil {
			fail(w, *refused)
			return
		}
		if strings.HasPrefix(path, "availability") || strings.HasPrefix(path, "tenancies") {
			// These two always come whole.
			answer(w, 200, all)
			return
		}
		pages(w, r, all)
	})
}

// listing reads things of a kind. fits are the fields a list can be narrowed
// by; without its compartment nothing is listed.
func (c *Cloud) listing(path, kind string, fits ...string) {
	c.read(path, func(region string, r *http.Request) ([]M, *Failure) {
		q := r.URL.Query()
		if q.Get("compartmentId") != Tenancy {
			return nil, hidden()
		}
		out := []M{}
		for _, t := range c.things {
			if t.kind == kind && t.region == region && c.shown(t) && matches(t, q, fits) {
				out = append(out, t.f)
			}
		}
		return out, nil
	})
}

func matches(t *thing, q url.Values, fits []string) bool {
	for _, f := range fits {
		if want := q.Get(f); want != "" && t.f[f] != want {
			return false
		}
	}
	return true
}

func (c *Cloud) reading() {
	c.identity()
	c.mux.HandleFunc("GET "+base+"securityLists/{id}", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if t := c.get("securitylist", r.PathValue("id")); t != nil {
			answer(w, 200, t.f)
			return
		}
		fail(w, *hidden())
	})
	c.listing("vcns", "vcn")
	c.listing("subnets", "subnet", "vcnId")
	c.listing("internetGateways", "internetgateway", "vcnId")
	c.listing("networkSecurityGroups", "networksecuritygroup", "vcnId")
	c.listing("instances", "instance")
	c.listing("volumes", "volume")
	c.listing("vnicAttachments", "vnicattachment", "instanceId")
	c.listing("volumeAttachments", "volumeattachment", "instanceId")
	c.listing("publicIps", "publicip", "lifetime", "scope")
	c.read("privateIps", func(_ string, r *http.Request) ([]M, *Failure) {
		out := []M{}
		for _, t := range c.where("privateip", "vnicId", r.URL.Query().Get("vnicId")) {
			out = append(out, t.f)
		}
		return out, nil
	})
	c.read("networkSecurityGroups/{id}/securityRules", func(_ string, r *http.Request) ([]M, *Failure) {
		g := c.get("networksecuritygroup", r.PathValue("id"))
		if g == nil || !c.shown(g) {
			return nil, hidden()
		}
		out := []M{}
		for _, one := range c.where("rule", "group", g.id) {
			out = append(out, fields(one.f["rule"]))
		}
		return out, nil
	})
	c.read("networkSecurityGroups/{id}/vnics", func(_ string, r *http.Request) ([]M, *Failure) {
		g := c.get("networksecuritygroup", r.PathValue("id"))
		if g == nil || !c.shown(g) {
			return nil, hidden()
		}
		out := []M{}
		for _, card := range c.behind(g) {
			for _, plug := range c.where("vnicattachment", "vnicId", card.id) {
				out = append(out, M{"vnicId": card.id, "resourceId": plug.f["instanceId"]})
			}
		}
		return out, nil
	})
	c.one("vnics/{id}", "vnic")
	c.one("privateIps/{id}", "privateip")
	c.mux.HandleFunc("POST "+base+"computeCapacityReports", c.room)
	c.catalogue()
}

func (c *Cloud) one(path, kind string) {
	c.mux.HandleFunc("GET "+base+path, func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if t := c.get(kind, r.PathValue("id")); t != nil && c.shown(t) {
			answer(w, 200, t.f)
			return
		}
		fail(w, *hidden())
	})
}

func (c *Cloud) identity() {
	c.mux.HandleFunc("GET "+base+"tenancies/{id}", func(w http.ResponseWriter, _ *http.Request) { answer(w, 200, M{"id": Tenancy, "name": "flui-test"}) })
	c.read("tenancies/{id}/regionSubscriptions", func(string, *http.Request) ([]M, *Failure) {
		if c.faults.NoRegions {
			return nil, hidden()
		}
		return []M{{"regionKey": "FRA", "regionName": Region, "status": "READY", "isHomeRegion": true}, {"regionKey": "LIN", "regionName": Second, "status": "READY"}}, nil
	})
	c.read("availabilityDomains", func(region string, _ *http.Request) ([]M, *Failure) {
		out := []M{}
		for _, z := range zoneNames(region) {
			out = append(out, M{"name": z, "id": "ocid1.availabilitydomain.oc1..aaaa" + z[len(z)-1:]})
		}
		return out, nil
	})
}

func (c *Cloud) catalogue() {
	c.read("shapes", func(_ string, r *http.Request) ([]M, *Failure) {
		out := []M{}
		for _, s := range shapes {
			if offered(r.URL.Query().Get("availabilityDomain"), s) {
				out = append(out, M{"shape": s, "isFlexible": strings.HasSuffix(s, "Flex")})
			}
		}
		return out, nil
	})
	c.read("images", func(region string, r *http.Request) ([]M, *Failure) {
		out, q := []M{}, r.URL.Query()
		version := q.Get("operatingSystemVersion")
		if q.Get("operatingSystem") != "Canonical Ubuntu" || version != "24.04" && version != "22.04" {
			return out, nil
		}
		return images(region, version, q.Get("shape")), nil
	})
}

func images(region, version, shape string) []M {
	arch := ""
	if strings.Contains(shape, ".A1.") {
		arch = "aarch64-"
	}
	out := []M{}
	for _, one := range []struct{ name, day string }{{"", "2026-09-01"}, {"", "2026-11-01"}, {"Minimal-", "2026-12-01"}} {
		name := "Canonical-Ubuntu-" + version + "-" + one.name + arch + one.day
		out = append(out, M{"id": "ocid1.image.oc1." + region + "." + strings.ToLower(name), "displayName": name, "lifecycleState": "AVAILABLE", "timeCreated": one.day + "T00:00:00Z"})
	}
	return out
}

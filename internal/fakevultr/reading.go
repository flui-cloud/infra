package fakevultr

import (
	"net/http"
	"slices"
	"time"
)

func plan(id, kind string, cores, ram, disk int, monthly, hourly any, elsewhere M, locations ...string) M {
	return M{"id": id, "vcpu_count": cores, "ram": ram, "disk": disk, "disk_count": 1, "bandwidth": 1024, "monthly_cost": monthly, "hourly_cost": hourly,
		"type": kind, "locations": locations, "location_cost": elsewhere, "storage_type": "local_storage"}
}

var plans = []M{
	plan("vc2-1c-0.5gb-v6", "vc2", 1, 512, 10, 2.5, 0.004, M{}, "ams"),
	plan("vc2-1c-1gb", "vc2", 1, 1024, 25, 5, 0.007, M{"sao": M{"monthly_cost": 7.5, "hourly_cost": 0.01}}, "ams", "fra", "sao"),
	plan("vc2-2c-4gb", "vc2", 2, 4096, 80, 20, 0.027, M{}, "ams", "fra"),
	plan("voc-g-2c-8gb-50s-amd", "voc", 2, 8192, 50, 60, 0.082, M{}, "ams"),
	plan("vcg-a16-2c-8g-2vram", "vcg", 2, 8192, 50, 43, 0.059, M{}, "ams"),
	plan("vx1-c-2c-4g", "vx1", 2, 4096, 1, 29.2, 0.04, M{}, "ams"),
}

func region(id, city, country string, options ...string) M {
	return M{"id": id, "city": city, "country": country, "continent": "Europe", "options": options, "connectivity": []string{"public_ip"}}
}

var regions = []M{
	region("ams", "Amsterdam", "NL", "block_storage_storage_opt", "block_storage_high_perf"),
	region("fra", "Frankfurt", "DE", "block_storage_storage_opt"),
	region("sao", "São Paulo", "BR", "block_storage_storage_opt"),
	region("zzz", "Newtown", "XX"),
}

var systems = []M{
	{"id": 1743, "name": "Ubuntu 22.04 LTS x64", "arch": "x64", "family": "ubuntu"},
	{"id": 2136, "name": "Debian 12 x64 (bookworm)", "arch": "x64", "family": "debian"},
	{"id": 2284, "name": "Ubuntu 24.04 LTS x64", "arch": "x64", "family": "ubuntu"},
	{"id": 2838, "name": "Ubuntu 26.10 x64", "arch": "x64", "family": "ubuntu"},
}

func fixed(all []M) func(*http.Request) ([]any, bool) {
	out := []any{}
	for _, one := range all {
		out = append(out, one)
	}
	return func(*http.Request) ([]any, bool) { return out, true }
}

func (c *Cloud) shownAs(kind string, view func(*thing) M) func(*http.Request) ([]any, bool) {
	return func(*http.Request) ([]any, bool) {
		out := []any{}
		for _, t := range c.all(kind) {
			out = append(out, view(t))
		}
		return out, true
	}
}

func date(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05+00:00") }

func (c *Cloud) instance(t *thing) M {
	out := M{"id": t.id, "label": t.f["label"], "plan": t.f["plan"], "region": t.f["region"], "tags": t.f["tags"], "date_created": date(t.made),
		"firewall_group_id": text(t.f["firewall_group_id"]), "os_id": t.f["os_id"], "hostname": t.f["hostname"], "allowed_bandwidth": 1, "max_extra_ipv4": 2,
		"kvm": "https://console.example.test/" + t.id, "vpcs": []M{}, "internal_ip": "", "v6_main_ip": "",
		"status": "pending", "power_status": "running", "server_status": "none", "main_ip": "0.0.0.0", "default_password": "shown-once"}
	if !c.ready(t) {
		return out
	}
	out["status"], out["server_status"], out["main_ip"] = "active", "installingbooting", "203.0.113.10"
	if time.Since(t.made) < 2*c.faults.Ready {
		return out
	}
	out["server_status"] = "ok"
	if text(t.f["power"]) != "" {
		out["power_status"] = t.f["power"]
	}
	if joined, _ := t.f["attach_vpc"].([]any); len(joined) > 0 {
		out["vpcs"], out["internal_ip"] = []M{{"id": joined[0], "subnet": "10.0.0.0"}}, "10.0.0.3"
	}
	return out
}

func (c *Cloud) block(t *thing) M {
	status := "pending"
	if c.ready(t) {
		status = "active"
	}
	return M{"id": t.id, "label": t.f["label"], "region": t.f["region"], "size_gb": t.f["size_gb"], "block_type": t.f["block_type"], "status": status,
		"attached_to_instance": text(t.f["server"]), "mount_id": text(t.f["region"]) + "-" + t.id[:8], "date_created": date(t.made), "cost": 1}
}

func (c *Cloud) group(t *thing) M {
	return M{"id": t.id, "description": t.f["description"], "date_created": date(t.made)}
}

func (c *Cloud) vpc(t *thing) M {
	return M{"id": t.id, "description": t.f["description"], "region": t.f["region"], "v4_subnet": t.f["v4_subnet"], "v4_subnet_mask": t.f["v4_subnet_mask"], "date_created": date(t.made)}
}

func key(t *thing) M {
	return M{"id": t.id, "name": t.f["name"], "ssh_key": t.f["ssh_key"], "date_created": date(t.made)}
}

func (c *Cloud) in(network string) []*thing {
	out := []*thing{}
	for _, t := range c.things {
		if joined, _ := t.f["attach_vpc"].([]any); t.kind == "instances" && slices.Contains(joined, any(network)) {
			out = append(out, t)
		}
	}
	return out
}

func (c *Cloud) reading() {
	c.mux.HandleFunc("GET /v2/account", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, 200, M{"account": M{"name": "Somebody", "email": "somebody@example.test", "acls": c.ACL, "balance": 0}})
	})
	c.mux.HandleFunc("GET /v2/regions/{id}/availability", func(w http.ResponseWriter, r *http.Request) {
		answer(w, 200, M{"available_plans": map[string][]string{"ams": {"vbm-4c-32gb", "vc2-1c-1gb", "voc-g-2c-8gb-50s-amd"}, "fra": {"vc2-1c-1gb", "vc2-2c-4gb"}}[r.PathValue("id")]})
	})
	c.mux.HandleFunc("GET /v2/instances/{id}/bandwidth", func(w http.ResponseWriter, _ *http.Request) {
		now := time.Now().UTC()
		before := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).Add(-time.Hour)
		answer(w, 200, M{"bandwidth": M{now.Format("2006-01-02"): M{"incoming_bytes": 100, "outgoing_bytes": 200}, before.Format("2006-01-02"): M{"incoming_bytes": 7, "outgoing_bytes": 9}}})
	})
	c.list("GET /v2/organizations", "orgs", fixed([]M{{"id": Organization, "name": "Example", "type": "personal"}}))
	c.list("GET /v2/plans", "plans", fixed(plans))
	c.list("GET /v2/regions", "regions", fixed(regions))
	c.list("GET /v2/os", "os", fixed(systems))
	c.list("GET /v2/instances", "instances", c.shownAs("instances", c.instance))
	c.list("GET /v2/blocks", "blocks", c.shownAs("blocks", c.block))
	c.list("GET /v2/firewalls", "firewall_groups", c.shownAs("firewalls", c.group))
	c.list("GET /v2/vpcs", "vpcs", c.shownAs("vpcs", c.vpc))
	c.list("GET /v2/ssh-keys", "ssh_keys", c.shownAs("ssh-keys", key))
	c.list("GET /v2/firewalls/{id}/rules", "firewall_rules", func(r *http.Request) ([]any, bool) {
		g, out := c.find("firewalls", r.PathValue("id")), []any{}
		if g != nil {
			for _, one := range g.rules {
				out = append(out, one)
			}
		}
		return out, g != nil
	})
	c.list("GET /v2/vpcs/{id}/attachments", "attachments", func(r *http.Request) ([]any, bool) {
		out := []any{}
		for _, t := range c.in(r.PathValue("id")) {
			out = append(out, M{"id": t.id, "type": "vps"})
		}
		return out, c.find("vpcs", r.PathValue("id")) != nil
	})
	c.one("GET /v2/instances/{id}", "instances", "instance", c.instance)
	c.one("GET /v2/blocks/{id}", "blocks", "block", c.block)
	c.one("GET /v2/firewalls/{id}", "firewalls", "firewall_group", c.group)
	c.one("GET /v2/vpcs/{id}", "vpcs", "vpc", c.vpc)
}

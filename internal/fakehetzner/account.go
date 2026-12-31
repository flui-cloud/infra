// Package fakehetzner answers the reading calls and the DNS writes of a Hetzner
// project that exists only here, in the shapes Hetzner has used since November
// 2026.
package fakehetzner

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const Token = "fake-hetzner-token-0123456789"

type M = map[string]any

type Account struct {
	Lists map[string][]M
	// Asked counts the calls.
	Asked atomic.Int64
	// Broken is answered to every call instead of the data.
	Broken func(w http.ResponseWriter) bool
	// FailActions ends every change that was accepted in an error.
	FailActions bool
	// Writes counts the changes that were accepted.
	Writes atomic.Int64

	mu      sync.Mutex
	actions []*action
}

func place(name, city, country, zone string) M {
	return M{"id": 1, "name": name, "description": city + " DC Park 1", "city": city, "country": country, "network_zone": zone, "latitude": 50.4, "longitude": 12.3}
}

func amounts(net, gross string) M { return M{"net": net, "gross": gross} }

func size(id int, name, arch string, cores int, memory float64, hourly string, locations ...M) M {
	prices := []M{}
	for _, l := range locations {
		prices = append(prices, M{"location": l["name"], "price_hourly": amounts(hourly, hourly+"9"), "price_monthly": amounts("3.79", "4.51"),
			"included_traffic": 21990232555520, "price_per_tb_traffic": amounts("1.0", "1.19")})
	}
	return M{"id": id, "name": name, "description": strings.ToUpper(name), "cores": cores, "memory": memory, "disk": cores * 20, "storage_type": "local",
		"cpu_type": "shared", "category": "Cost-optimized", "architecture": arch, "prices": prices, "locations": locations}
}

func at(name string, available bool, deprecation any) M {
	return M{"id": 1, "name": name, "available": available, "recommended": false, "deprecation": deprecation}
}

// New holds two servers, one of them without anything optional.
func New() *Account {
	fsn, hel := place("fsn1", "Falkenstein", "DE", "eu-central"), place("hel1", "Helsinki", "FI", "eu-central")
	gone := M{"announced": "2025-10-16T00:00:00Z", "unavailable_after": "2026-01-01T00:00:00Z"}
	leaving := M{"announced": "2026-10-16T00:00:00Z", "unavailable_after": "2099-01-01T00:00:00Z"}
	small := size(104, "cx23", "x86", 2, 4, "0.0056", at("fsn1", true, nil), at("hel1", false, nil))
	arm := size(45, "cax11", "arm", 2, 4, "0.0061", at("fsn1", true, nil), at("hel1", true, leaving))
	old := size(22, "cpx11", "x86", 2, 2, "0.0072", at("fsn1", false, gone), at("hel1", true, leaving))
	mine := M{"managed-by": "flui-cloud", "flui-cluster-id": "c1", "flui-installation": "home", "flui-key": "server-1", "flui-role": "main"}
	a := &Account{Lists: map[string][]M{
		"locations":    {fsn, hel, place("sin", "Singapore", "SG", "ap-southeast")},
		"server_types": {small, arm, old},
		"servers": {
			{"id": 1001, "name": "c1-master", "status": "running", "created": "2026-08-28T21:52:00Z", "location": fsn, "server_type": small,
				"public_net":  M{"ipv4": M{"id": 5, "ip": "203.0.113.10"}, "ipv6": M{"id": 6, "ip": "2001:db8:1:2::/64"}, "floating_ips": []int{}},
				"private_net": []M{{"network": 3001, "ip": "10.0.1.2", "alias_ips": []string{}}}, "image": M{"os_flavor": "ubuntu", "os_version": "24.04"},
				"rescue_enabled": false, "locked": false, "outgoing_traffic": 1000, "ingoing_traffic": 2000, "included_traffic": 21990232555520,
				"labels": mine, "volumes": []int{2001}, "load_balancers": []int{}, "primary_disk_size": 40},
			{"id": 1002, "name": "by-hand", "status": "off", "created": "2026-01-02T03:04:05Z", "location": hel, "server_type": arm,
				"public_net": M{"ipv4": nil, "ipv6": nil, "floating_ips": []int{}}, "private_net": []M{}, "image": nil, "rescue_enabled": true, "locked": false,
				"outgoing_traffic": nil, "ingoing_traffic": nil, "included_traffic": nil, "labels": M{}, "volumes": []int{}, "load_balancers": []int{}, "primary_disk_size": 40},
		},
		"volumes": {
			{"id": 2001, "name": "c1-shared", "size": 20, "server": 1001, "assignee": M{"id": 1001, "type": "server"}, "status": "available", "location": fsn, "created": "2026-08-28T21:53:00Z",
				"linux_device": "/dev/disk/by-id/scsi-0HC_Volume_2001", "format": nil, "labels": mine},
			{"id": 2002, "name": "loose", "size": 10, "server": nil, "assignee": nil, "status": "available", "location": hel, "created": "2026-08-29T21:53:00Z",
				"linux_device": "/dev/disk/by-id/scsi-0HC_Volume_2002", "format": nil, "labels": M{}},
		},
		"networks": {{"id": 3001, "name": "c1-net", "ip_range": "10.0.0.0/16", "servers": []int{1001}, "load_balancers": []int{}, "routes": []M{}, "created": "2026-08-28T21:51:00Z",
			"labels": mine, "subnets": []M{{"type": "cloud", "ip_range": "10.0.1.0/24", "network_zone": "eu-central", "gateway": "10.0.0.1"}}}},
		"firewalls": {{"id": 4001, "name": "c1-firewall", "created": "2026-08-28T21:51:00Z", "labels": mine,
			"applied_to": []M{{"type": "server", "server": M{"id": 1001}}, {"type": "label_selector", "label_selector": M{"selector": "a=b"},
				"applied_to_resources": []M{{"type": "server", "server": M{"id": 1002}}, {"type": "server", "server": M{"id": 1001}}}}},
			"rules": []M{{"description": "web", "direction": "in", "protocol": "tcp", "port": "443", "source_ips": []string{"0.0.0.0/0", "::/0"}, "destination_ips": []string{}},
				{"description": nil, "direction": "out", "protocol": "icmp", "port": nil, "source_ips": []string{}, "destination_ips": []string{"0.0.0.0/0"}}}}},
		"ssh_keys": {
			{"id": 5001, "name": "flui", "fingerprint": "aa:bb", "public_key": "ssh-ed25519 AAAA flui", "labels": mine, "created": "2026-08-28T21:50:00Z"},
			{"id": 5002, "name": "laptop", "fingerprint": "cc:dd", "public_key": "ssh-ed25519 BBBB me", "labels": M{}, "created": "2026-08-28T21:50:00Z"},
		},
		"zones": {{"id": 6001, "name": "example.test", "ttl": 3600, "status": "ok", "record_count": 3, "mode": "primary"}},
		"rrsets": {
			{"id": "@/A", "name": "@", "type": "A", "ttl": 300, "labels": mine, "records": []M{{"value": "203.0.113.10"}, {"value": "203.0.113.11"}}},
			{"id": "www/CNAME", "name": "www", "type": "CNAME", "ttl": nil, "labels": M{}, "records": []M{{"value": "example.test."}}},
		},
	}}
	return a
}

func fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(M{"error": M{"code": code, "message": code + " happened"}})
}

func (a *Account) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.Asked.Add(1)
	if r.Header.Get("Authorization") != "Bearer "+Token {
		fail(w, 401, "unauthorized")
		return
	}
	if a.Broken != nil && a.Broken(w) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.finish()
	if a.dns(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		fail(w, 405, "method_not_allowed")
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	kind := parts[0]
	if kind == "zones" && len(parts) == 3 && parts[2] == "rrsets" {
		if parts[1] != "6001" && parts[1] != "example.test" {
			fail(w, 404, "not_found")
			return
		}
		kind, parts = "rrsets", parts[:1]
	}
	w.Header().Set("Content-Type", "application/json")
	if kind == "pricing" {
		_ = json.NewEncoder(w).Encode(M{"pricing": M{"currency": "EUR", "vat_rate": "19.00", "volume": M{"price_per_gb_month": amounts("0.0440", "0.0524")},
			"primary_ips": []M{{"type": "ipv6", "prices": []M{{"location": "fsn1", "price_hourly": amounts("0", "0")}}},
				{"type": "ipv4", "prices": []M{{"location": "fsn1", "price_hourly": amounts("0.0008", "0.00095"), "price_monthly": amounts("0.5000", "0.5950")}}}},
			"server_types": a.Lists["server_types"]}})
		return
	}
	list, known := a.Lists[kind]
	if !known {
		fail(w, 404, "not_found")
		return
	}
	if len(parts) == 2 {
		for _, one := range list {
			if fmt.Sprint(one["id"]) == parts[1] {
				_ = json.NewEncoder(w).Encode(M{strings.TrimSuffix(kind, "s"): one})
				return
			}
		}
		fail(w, 404, "not_found")
		return
	}
	q, shown := r.URL.Query(), []M{}
	for _, one := range list {
		if matches(one, q.Get("label_selector")) && (kind != "rrsets" || (q.Get("name") == "" || q.Get("name") == one["name"]) && (q.Get("type") == "" || q.Get("type") == one["type"])) {
			shown = append(shown, one)
		}
	}
	// Pages are kept small so that following them is always tried.
	size, page := 2, 1
	if n, err := strconv.Atoi(q.Get("page")); err == nil {
		page = n
	}
	if n, err := strconv.Atoi(q.Get("per_page")); err == nil && n > 50 {
		fail(w, 422, "invalid_input")
		return
	}
	if q.Get("page") == "" {
		size = 25
	}
	from, to := min((page-1)*size, len(shown)), min(page*size, len(shown))
	var next any
	if to < len(shown) {
		next = page + 1
	}
	_ = json.NewEncoder(w).Encode(M{kind: shown[from:to], "meta": M{"pagination": M{"page": page, "per_page": size, "previous_page": nil,
		"next_page": next, "last_page": max(1, (len(shown)+size-1)/size), "total_entries": len(shown)}}})
}

func matches(one M, selector string) bool {
	have, _ := one["labels"].(M)
	for _, term := range strings.Split(selector, ",") {
		k, v, asked := strings.Cut(strings.Replace(term, "==", "=", 1), "=")
		if asked && have[k] != v {
			return false
		}
	}
	return true
}

package fakeproxmox

import (
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const gigabyte = 1 << 30

// Root is the fingerprint of the authority this Proxmox made for itself.
var Root = strings.TrimSuffix(strings.Repeat("AB:", 32), ":")

func (c *Cloud) read(name string, sent url.Values) (any, *Failure) {
	node := sent.Get("node")
	switch strings.TrimPrefix(short(name), "get ") {
	case "version":
		release := c.faults.Release
		if release == "" {
			release = "9.1.4"
		}
		return M{"release": release[:3], "version": release, "repoid": "0123456789abcdef"}, nil
	case "access permissions":
		return c.permissions(sent.Get("path")), nil
	case "cluster resources":
		if sent.Get("type") == "node" {
			return c.nodes(), nil
		}
		return c.guests(), nil
	case "cluster nextid":
		n := Standing
		for c.machine(n) != nil {
			n++
		}
		return strconv.Itoa(n), nil
	case "certificates info":
		return []M{{"filename": "pve-root-ca.pem", "fingerprint": Root}, {"filename": "pve-ssl.pem", "fingerprint": strings.ReplaceAll(Root, "AB", "CD")}}, nil
	case "storage":
		return c.stores(), nil
	case "network":
		return []M{{"iface": "vmbr0", "type": "bridge", "active": 1, "cidr": "10.0.0.2/24"}}, nil
	case "storage content":
		out := []M{}
		for _, file := range c.images[node+"/"+sent.Get("storage")] {
			out = append(out, M{"volid": sent.Get("storage") + ":import/" + file, "format": "qcow2", "size": 600 << 20})
		}
		return out, nil
	case "tasks":
		return c.active(node, sent), nil
	case "tasks status":
		return c.about(sent.Get("upid"))
	}
	vmid, _ := strconv.Atoi(sent.Get("vmid"))
	m := c.machine(vmid)
	if m != nil && c.faults.Moving == vmid {
		c.faults.Moving, m.node = 0, map[string]string{Node: Other, Other: Node}[m.node]
	}
	if m == nil || m.node != node {
		return nil, missing(vmid, node)
	}
	if strings.HasSuffix(name, "/config") {
		return m.shown(sent.Get("current") == "1"), nil
	}
	return m.current(), nil
}

func (m *machine) shown(current bool) M {
	out := maps.Clone(m.config)
	if !current {
		maps.Copy(out, m.pending)
	}
	if m.lock != "" {
		out["lock"] = m.lock
	}
	return out
}

func (m *machine) current() M {
	out := M{"vmid": m.vmid, "status": "stopped", "qmpstatus": "stopped", "uptime": 0, "ha": M{"managed": 0}}
	if m.on {
		out["status"], out["qmpstatus"], out["uptime"] = "running", "running", int(time.Since(m.started).Seconds())
	}
	if m.lock != "" {
		out["lock"] = m.lock
	}
	return out
}

func (c *Cloud) nodes() []M {
	out := []M{}
	for name, memory := range map[string]int{Node: 64, Other: 16} {
		n := M{"id": "node/" + name, "type": "node", "node": name, "status": "online", "maxcpu": 16, "maxmem": memory * gigabyte, "mem": 4 * gigabyte}
		if c.faults.Off == name {
			n = M{"id": "node/" + name, "type": "node", "node": name, "status": "offline"}
		} else if slices.Contains(c.faults.Lacking, "Sys.Audit") {
			n = M{"id": "node/" + name, "type": "node", "node": name, "status": "online"}
		}
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b M) int { return strings.Compare(text(a["node"]), text(b["node"])) })
	return out
}

// guests leaves out what the token may not see, without a word.
func (c *Cloud) guests() []M {
	out := []M{{"id": "lxc/900", "type": "lxc", "vmid": 900, "node": Node, "status": "running", "tags": "flui"}}
	if slices.Contains(c.faults.Lacking, "VM.Audit") {
		return []M{}
	}
	for _, m := range c.machines {
		if !c.shown(m) {
			continue
		}
		one := M{"id": "qemu/" + strconv.Itoa(m.vmid), "type": "qemu", "vmid": m.vmid, "node": m.node, "status": m.current()["status"], "template": 0}
		if tags := text(m.config["tags"]); tags != "" {
			one["tags"] = tags
		}
		if m.lock != "" {
			one["lock"] = m.lock
		}
		out = append(out, one)
	}
	return out
}

func (c *Cloud) stores() []M {
	local := "iso,vztmpl,backup,import"
	if c.faults.NoImport {
		local = "iso,vztmpl,backup"
	}
	out := []M{{"storage": "local", "type": "dir", "content": local, "active": 1, "enabled": 1, "avail": 100 * gigabyte},
		{"storage": "local-lvm", "type": "lvmthin", "content": "rootdir,images", "active": 1, "enabled": 1, "avail": 500 * gigabyte}}
	if c.faults.More {
		out[0]["content"], out[0]["storage"], out[1]["storage"] = "images,import", "ceph", "fast"
	}
	return out
}

func (t *task) line() M {
	return M{"upid": t.upid, "node": t.node, "type": t.sort, "id": strconv.Itoa(t.vmid), "user": TokenID, "pid": 1, "pstart": 1, "starttime": 1}
}

func (c *Cloud) active(node string, sent url.Values) []M {
	out := []M{}
	for _, t := range c.tasks {
		if t.then == nil || t.node != node || sent.Get("vmid") != "" && sent.Get("vmid") != strconv.Itoa(t.vmid) || sent.Get("typefilter") != "" && sent.Get("typefilter") != t.sort {
			continue
		}
		one := t.line()
		one["status"] = "RUNNING"
		out = append(out, one)
	}
	for _, t := range c.tasks {
		// Proxmox takes a moment to put away the ones that are over.
		if t.then == nil && t.node == node && time.Since(t.until) < 50*time.Millisecond {
			one := t.line()
			one["status"] = "OK"
			out = append(out, one)
		}
	}
	return out
}

func (c *Cloud) about(upid string) (any, *Failure) {
	for _, t := range c.tasks {
		if t.upid != upid {
			continue
		}
		out := t.line()
		if out["status"] = "running"; t.then == nil {
			out["status"], out["exitstatus"] = "stopped", t.exit
		}
		return out, nil
	}
	return nil, &Failure{500, "no such task"}
}

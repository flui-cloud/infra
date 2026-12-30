package fakeproxmox

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (c *Cloud) write(call string, sent url.Values) (any, *Failure) {
	node := sent.Get("node")
	vmid, _ := strconv.Atoi(sent.Get("vmid"))
	switch call {
	case "post storage download-url":
		return c.download(node, sent)
	case "post qemu":
		return c.create(node, vmid, sent)
	}
	m := c.machine(vmid)
	if m == nil || m.node != node {
		return nil, missing(vmid, node)
	}
	if m.lock != "" {
		return nil, &Failure{500, "VM is locked (" + m.lock + ")"}
	}
	switch call {
	case "post qemu config":
		return c.configure(m, sent)
	case "put qemu resize":
		return c.enlarge(m, sent.Get("disk"), sent.Get("size"))
	case "delete qemu":
		return c.destroy(m)
	case "post qemu status start":
		return c.begin("qmstart", node, vmid, func() { m.on, m.started = true, time.Now() }), nil
	case "post qemu status stop":
		return c.begin("qmstop", node, vmid, func() { m.on = false }), nil
	case "post qemu status shutdown":
		return c.begin("qmshutdown", node, vmid, func() { m.on = false }), nil
	case "post qemu status reboot":
		if !m.on {
			return nil, &Failure{500, fmt.Sprintf("VM %d not running", vmid)}
		}
		if time.Since(m.started) < c.faults.Boots {
			c.faults.Broken = map[string][]string{"qmreboot": {"VM quit/powerdown failed - got timeout"}}
		}
		return c.begin("qmreboot", node, vmid, func() { m.started = time.Now() }), nil
	case "post qemu status reset":
		return c.begin("qmreset", node, vmid, nil), nil
	}
	return nil, &Failure{501, "not simulated: " + call}
}

func (c *Cloud) download(node string, sent url.Values) (any, *Failure) {
	at, file := node+"/"+sent.Get("storage"), sent.Get("filename")
	if c.faults.NoImport {
		return nil, &Failure{500, "storage '" + sent.Get("storage") + "' is not configured for content-type 'import'"}
	}
	if !strings.HasSuffix(file, ".qcow2") {
		return nil, &Failure{400, "invalid filename or wrong extension"}
	}
	upid := c.begin("download", node, 0, nil)
	t := c.tasks[len(c.tasks)-1]
	if t.then != nil {
		return upid, nil
	}
	t.then = func() {
		if slices.Contains(c.images[at], file) {
			t.exit = "refusing to override existing file '" + file + "'"
			return
		}
		c.images[at] = append(c.images[at], file)
	}
	return upid, nil
}

func keep(m *machine, sent url.Values) {
	for k := range sent {
		if !slices.Contains([]string{"node", "vmid", "digest"}, k) {
			m.config[k] = sent.Get(k)
		}
	}
	m.touched()
}

// create holds the number first. The notes and the tags come later, once the
// task is over.
func (c *Cloud) create(node string, vmid int, sent url.Values) (any, *Failure) {
	if m := c.machine(vmid); m != nil {
		return nil, &Failure{500, fmt.Sprintf("unable to create VM %d - VM %d already exists on node '%s'", vmid, vmid, m.node)}
	}
	if keys, err := url.PathUnescape(sent.Get("sshkeys")); err != nil || !strings.HasPrefix(keys, "ssh-") || strings.Contains(sent.Get("sshkeys"), " ") {
		return nil, &Failure{400, "Parameter verification failed. sshkeys: invalid format - invalid urlencoded string"}
	}
	m := &machine{vmid: vmid, node: node, lock: "create", made: time.Now(), config: M{"digest": "0"}}
	c.machines = append(c.machines, m)
	return c.begin("qmcreate", node, vmid, func() {
		m.lock = ""
		keep(m, sent)
		m.config["net0"] = strings.Replace(sent.Get("net0"), "virtio", "virtio=BC:24:11:00:00:01", 1)
		m.config["meta"] = fmt.Sprintf("creation-qemu=10.1.2,ctime=%d", time.Now().Unix())
		// Proxmox ends the notes with a new line.
		m.config["description"] = sent.Get("description") + "\n"
	}), nil
}

func (c *Cloud) configure(m *machine, sent url.Values) (any, *Failure) {
	if was := sent.Get("digest"); was != "" && was != text(m.config["digest"]) {
		return nil, &Failure{500, "checksum mismatch (file change by other user?)"}
	}
	for k := range sent {
		at := sent.Get(k)
		if _, from, imports := strings.Cut(at, "import-from="); imports {
			storage, file, _ := strings.Cut(strings.Split(from, ",")[0], ":import/")
			if !slices.Contains(c.images[m.node+"/"+storage], file) {
				return nil, &Failure{500, "volume '" + from + "' does not exist"}
			}
		}
	}
	if c.busy(m.vmid) {
		return nil, &Failure{500, fmt.Sprintf("can't lock file '/var/lock/qemu-server/lock-%d.conf' - got timeout", m.vmid)}
	}
	half := -1
	if len(c.faults.Broken["qmconfig"]) > 0 {
		half = c.faults.Half
	}
	return c.begin("qmconfig", m.node, m.vmid, func() { m.apply(sent, half) }), nil
}

// apply makes the disks one after the other. They are on the server only once
// all of them are there.
func (m *machine) apply(sent url.Values, half int) {
	if m.pending == nil {
		m.pending = M{}
	}
	for _, k := range slices.Sorted(maps.Keys(sent)) {
		if k == "node" || k == "vmid" || k == "digest" {
			continue
		}
		if half == 0 {
			m.touched()
			return
		}
		half--
		if old := text(m.pending[k]); strings.HasPrefix(k, "scsi") && old != "" {
			m.config["unused"+strconv.Itoa(len(m.pending))] = old
		}
		m.pending[k] = m.disk(k, sent.Get(k))
	}
	maps.Copy(m.config, m.pending)
	m.pending = nil
	m.touched()
}

func (m *machine) disk(name, asked string) string {
	if !strings.HasPrefix(name, "scsi") {
		return asked
	}
	storage, rest, _ := strings.Cut(asked, ":")
	gb := strings.Split(rest, ",")[0] + "G"
	if gb == "0G" {
		gb = "3584M"
	}
	return fmt.Sprintf("%s:vm-%d-disk-%s,discard=on,size=%s", storage, m.vmid, name[4:], gb)
}

func (c *Cloud) enlarge(m *machine, disk, to string) (any, *Failure) {
	now := text(m.config[disk])
	if now == "" {
		return nil, &Failure{500, "disk '" + disk + "' does not exist"}
	}
	if want, _ := strconv.Atoi(strings.TrimSuffix(to, "G")); want < size(now) {
		return nil, &Failure{500, "shrinking disks is not supported"}
	}
	return c.begin("resize", m.node, m.vmid, func() {
		before, _, _ := strings.Cut(now, "size=")
		m.config[disk] = before + "size=" + to
		m.touched()
	}), nil
}

func (c *Cloud) destroy(m *machine) (any, *Failure) {
	if m.on {
		return nil, &Failure{500, fmt.Sprintf("VM %d is running - destroy failed", m.vmid)}
	}
	if text(m.config["protection"]) == "1" {
		return nil, &Failure{500, fmt.Sprintf("can't remove VM %d - protection mode enabled", m.vmid)}
	}
	return c.begin("qmdestroy", m.node, m.vmid, func() {
		c.machines = slices.DeleteFunc(c.machines, func(o *machine) bool { return o == m })
	}), nil
}

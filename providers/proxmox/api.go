package proxmox

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

// plain is a value Proxmox writes now as a number, now as text.
type plain string

func (p *plain) UnmarshalJSON(raw []byte) error {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		*p = plain(text)
		return nil
	}
	*p = plain(raw)
	return nil
}

func (p plain) number() int64 {
	n, err := strconv.ParseFloat(string(p), 64)
	if err != nil || math.IsNaN(n) {
		return 0
	}
	return int64(n)
}

func (p plain) on() bool { return p == "1" || p == "true" }

// thing is a line of the list of everything in the cluster.
type thing struct {
	Type     string `json:"type"`
	Node     string `json:"node"`
	Status   string `json:"status"`
	VMID     plain  `json:"vmid"`
	Tags     string `json:"tags"`
	Lock     string `json:"lock"`
	Template plain  `json:"template"`
	CPUs     plain  `json:"maxcpu"`
	Memory   plain  `json:"maxmem"`
	Used     plain  `json:"mem"`
	Arch     string `json:"host-arch"`
}

func (t thing) path() string { return guest(t.Node, int(t.VMID.number())) }

func onNode(node string) string { return "/nodes/" + url.PathEscape(node) }

func guest(node string, vmid int) string {
	return onNode(node) + "/qemu/" + strconv.Itoa(vmid)
}

// listed is whether one word is in a list, however Proxmox separates it.
func listed(list, one string) bool {
	return slices.Contains(strings.FieldsFunc(list, func(r rune) bool { return strings.ContainsRune(",; ", r) }), one)
}

func read[T any](ctx context.Context, a account, path string, query url.Values) (T, error) {
	var out T
	err := a.get(ctx, path, query, &out)
	return out, err
}

func (a account) things(ctx context.Context, kind string) ([]thing, error) {
	return read[[]thing](ctx, a, "/cluster/resources", url.Values{"type": {kind}})
}

// nodes are the computers. Without the right to look into them Proxmox shows
// only their names.
func (a account) nodes(ctx context.Context) ([]thing, error) {
	all, err := a.things(ctx, "node")
	for _, n := range all {
		if err == nil && n.Status == "online" && n.Memory.number() == 0 {
			e := protocol.Errorf(protocol.PermissionDenied, "The API token may not look into the computers of this Proxmox: it needs Sys.Audit on /nodes.")
			e.Permission = "Sys.Audit"
			return nil, e
		}
	}
	return all, err
}

// servers are the virtual machines. Without the right to see them Proxmox shows
// none, which must not read as "nothing there".
func (a account) servers(ctx context.Context) ([]thing, error) {
	all, err := a.things(ctx, "vm")
	out := []thing{}
	for _, t := range all {
		if t.Type == "qemu" && !t.Template.on() {
			out = append(out, t)
		}
	}
	return out, err
}

func (a account) sees(ctx context.Context) error {
	may, err := a.rights(ctx, "/vms")
	if err == nil && !may["VM.Audit"] {
		e := protocol.Errorf(protocol.PermissionDenied, "The API token may not see the servers in Proxmox: it needs VM.Audit on /vms.")
		e.Permission = "VM.Audit"
		return e
	}
	return err
}

// at is the virtual machine with a number, wherever it runs now.
func (a account) at(ctx context.Context, vmid int) (thing, error) {
	all, err := a.servers(ctx)
	if err != nil {
		return thing{}, err
	}
	for _, t := range all {
		if int(t.VMID.number()) == vmid {
			return t, nil
		}
	}
	if err := a.sees(ctx); err != nil {
		return thing{}, err
	}
	return thing{}, protocol.Errorf(protocol.NotFound, "Proxmox has no server %d.", vmid)
}

// rights are what the token may do in one place.
func (a account) rights(ctx context.Context, path string) (map[string]bool, error) {
	all, err := read[map[string]map[string]plain](ctx, a, "/access/permissions", url.Values{"path": {path}})
	out := map[string]bool{}
	for name := range all[path] {
		out[name] = true
	}
	return out, err
}

type config map[string]plain

func (a account) config(ctx context.Context, t thing) (config, error) {
	return read[config](ctx, a, t.path()+"/config", nil)
}

type current struct {
	Status string `json:"status"`
	QMP    string `json:"qmpstatus"`
	Lock   string `json:"lock"`
	Uptime plain  `json:"uptime"`
}

func (c current) up() time.Duration { return time.Duration(c.Uptime.number()) * time.Second }

func (a account) current(ctx context.Context, t thing) (current, error) {
	return read[current](ctx, a, t.path()+"/status/current", nil)
}

type store struct {
	Storage string `json:"storage"`
	Content string `json:"content"`
	Active  plain  `json:"active"`
	Enabled plain  `json:"enabled"`
	Free    plain  `json:"avail"`
}

func (s store) keeps(content string) bool {
	return s.Active.on() && s.Enabled.on() && listed(s.Content, content)
}

func (a account) stores(ctx context.Context, node string) ([]store, error) {
	return read[[]store](ctx, a, onNode(node)+"/storage", url.Values{"enabled": {"1"}})
}

func (a account) bridges(ctx context.Context, node string) ([]string, error) {
	all, err := read[[]struct {
		Iface string `json:"iface"`
	}](ctx, a, onNode(node)+"/network", url.Values{"type": {"any_bridge"}})
	out := []string{}
	for _, one := range all {
		out = append(out, one.Iface)
	}
	return out, err
}

type task struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	Exit   string `json:"exitstatus"`
}

// running are the tasks going on, on one server or of one sort.
func (a account) running(ctx context.Context, node string, only url.Values) (int, error) {
	only.Set("source", "active")
	all, err := read[[]task](ctx, a, onNode(node)+"/tasks", only)
	n := 0
	for _, t := range all {
		// One that ended a moment ago can still be among them.
		if t.Status == "" || t.Status == "RUNNING" {
			n++
		}
	}
	return n, err
}

// ended says how a task went: not yet, well, or why not.
func (a account) ended(ctx context.Context, node, upid string) (bool, error) {
	// The name of a task says on which computer it runs.
	if parts := strings.Split(upid, ":"); len(parts) > 2 && parts[0] == "UPID" {
		node = parts[1]
	}
	t, err := read[task](ctx, a, onNode(node)+"/tasks/"+url.PathEscape(upid)+"/status", nil)
	switch {
	case protocol.Is(err, protocol.NotFound):
		return true, nil
	case err != nil || t.Status != "stopped":
		return false, err
	case t.Exit == "OK" || strings.HasPrefix(t.Exit, "WARNINGS"):
		return true, nil
	}
	return true, protocol.Errorf(protocol.InvalidRequest, "Proxmox %s and could not finish: %s", doing(t.Type), rest.Short(t.Exit)).From("", rest.Short(t.Exit))
}

var sorts = map[string]string{"download": "was downloading the image", "qmcreate": "was making the server", "qmconfig": "was making the disks", "resize": "was enlarging a disk",
	"qmstart": "was starting the server", "qmstop": "was stopping the server", "qmshutdown": "was stopping the server", "qmreboot": "was rebooting the server", "qmreset": "was rebooting the server", "qmdestroy": "was deleting the server"}

func doing(kind string) string {
	if text := sorts[kind]; text != "" {
		return text
	}
	return fmt.Sprintf("was busy with %q", kind)
}

package proxmox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

func hash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:12])
}

// who tells one Proxmox from another by the authority it made for itself, which
// stays the same when a token or a certificate changes.
func (a account) who(ctx context.Context, node string) (contract.Account, error) {
	out := contract.Account{Fingerprint: "proxmox:" + hash(a.auth), FromCredential: true, Label: node, Kind: contract.AccountStandard}
	all, err := read[[]struct {
		File  string `json:"filename"`
		Print string `json:"fingerprint"`
	}](ctx, a, onNode(node)+"/certificates/info", nil)
	for _, c := range all {
		if c.File == "pve-root-ca.pem" && c.Print != "" {
			out.Fingerprint, out.FromCredential = "proxmox:"+hash(c.Print), false
		}
	}
	return out, err
}

// The methods a right can be missing for, by name.
const (
	creating  = "servers.create"
	deleting  = "servers.delete"
	switching = "servers.power"
	enlarging = "volumes.expand"

	switches = "VM.PowerMgmt"
)

// need is a right, where it is needed, and what does not work without it.
type need struct {
	path    string
	rights  []string
	methods []string
}

var needs = []need{
	{"/vms", []string{"VM.Audit"}, []string{"servers.list", "servers.get", creating, deleting, switching, "volumes.list", "volumes.get", enlarging}},
	{"/vms", []string{"VM.Allocate", "VM.Config.CDROM", "VM.Config.CPU", "VM.Config.Cloudinit", "VM.Config.Disk", "VM.Config.HWType", "VM.Config.Memory", "VM.Config.Network", "VM.Config.Options", switches}, []string{creating}},
	{"/vms", []string{"VM.Allocate", switches}, []string{deleting}},
	{"/vms", []string{switches}, []string{switching}},
	{"/vms", []string{"VM.Config.Disk"}, []string{enlarging}},
	{"/storage", []string{"Datastore.Audit", "Datastore.AllocateSpace", "Datastore.AllocateTemplate"}, []string{creating}},
	{"/nodes", []string{"Sys.Audit"}, []string{"catalogue.machines", creating}},
	{"/nodes", []string{"Sys.AccessNetwork"}, []string{creating}},
	{"/sdn/zones/localnetwork", []string{"SDN.Use"}, []string{creating}},
}

// lacks are the rights the token does not have, in words.
func (n need) lacks(have map[string]bool) []string {
	out := []string{}
	for _, right := range n.rights {
		if !have[right] {
			out = append(out, right+" on "+n.path)
		}
	}
	return out
}

// unavailable are the methods the token has no right to. One given in a narrower
// place can still be enough, so this only warns.
func (a account) unavailable(ctx context.Context) ([]contract.MissingMethod, error) {
	have, missing := map[string]map[string]bool{}, map[string][]string{}
	order := []string{}
	for _, n := range needs {
		if have[n.path] == nil {
			may, err := a.rights(ctx, n.path)
			if err != nil {
				return nil, err
			}
			have[n.path] = may
		}
		lacks := n.lacks(have[n.path])
		if len(lacks) == 0 {
			continue
		}
		for _, m := range n.methods {
			if missing[m] == nil {
				order = append(order, m)
			}
			missing[m] = append(missing[m], lacks...)
		}
	}
	out := []contract.MissingMethod{}
	for _, m := range order {
		out = append(out, contract.MissingMethod{Method: m, Reason: "The API token needs a role in Proxmox with " + strings.Join(missing[m], ", ") + "."})
	}
	return out, nil
}

// older is whether a version like 8.3 comes before another.
func older(have, than string) bool {
	x, y := strings.SplitN(have, ".", 3), strings.SplitN(than, ".", 3)
	for i := range 2 {
		a, _ := strconv.Atoi(at(x, i))
		b, _ := strconv.Atoi(at(y, i))
		if a != b {
			return a < b
		}
	}
	return false
}

func at(all []string, i int) string {
	if i < len(all) {
		return all[i]
	}
	return ""
}

func check(ctx context.Context, c *protocol.Connection, _ module.None) (contract.ConnectionReport, error) {
	out := contract.ConnectionReport{Unavailable: []contract.MissingMethod{}, Locations: []contract.Location{}, Limits: []contract.Limit{}, Warnings: []contract.Warning{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	out.Hosts = rest.Hosts(c.Settings["address"])
	v, err := read[struct {
		Release string `json:"release"`
		Version string `json:"version"`
	}](ctx, a, "/version", nil)
	if err != nil {
		return out, err
	}
	if v.Version == "" {
		return out, protocol.Errorf(protocol.Unavailable, "Something that is not Proxmox VE answered at this address.")
	}
	if older(v.Version, oldest) {
		return out, protocol.Errorf(protocol.NotSupported, "This is Proxmox VE %s. Flui needs %s or later.", v.Version, oldest)
	}
	// Not every token may look into the computers, and that is told below.
	nodes, err := a.things(ctx, "node")
	if err != nil {
		return out, err
	}
	first := ""
	for _, n := range nodes {
		on := n.Status == "online"
		if on && first == "" {
			first = n.Node
		}
		out.Locations = append(out.Locations, contract.Location{ID: n.Node, Name: n.Node, Zone: n.Node, Region: region, Available: on})
	}
	if first == "" {
		return out, protocol.Errorf(protocol.Unavailable, "No computer of this Proxmox is on.")
	}
	if out.Account, err = a.who(ctx, first); err != nil {
		return out, err
	}
	if out.Unavailable, err = a.unavailable(ctx); err != nil {
		return out, err
	}
	if out.Choices, err = a.choices(ctx, nodes); err != nil {
		return out, err
	}
	if len(out.Choices["images"]) == 0 {
		out.Warnings = append(out.Warnings, contract.Warning{Code: "no_image_storage", Message: "Servers cannot be made yet: no storage takes images to import." + remedy(forImages)})
	}
	return out, nil
}

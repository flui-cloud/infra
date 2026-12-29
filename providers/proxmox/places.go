package proxmox

import (
	"context"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// What Proxmox calls the kinds of content of a storage.
const (
	forDisks  = "images"
	forImages = "import"
)

// usual are the storages Proxmox makes by itself for the disks, and the bridge.
var usual = map[string][]string{forDisks: {"local-lvm", "local-zfs"}, forImages: {"local"}, "bridge": {"vmbr0"}}

// picked is what a person chose, or the only thing there is, or what Proxmox
// itself made. Between two others only a person can say.
func picked(field, chosen, kind, node string, there []string) (string, error) {
	what := map[string]string{forDisks: "storage for the disks of servers", forImages: "storage for images to import", "bridge": "network bridge"}[kind]
	if chosen != "" {
		if !slices.Contains(there, chosen) {
			return "", protocol.Invalid(field, "%q is no %s that this API token can use on %s.%s", chosen, what, node, remedy(kind))
		}
		return chosen, nil
	}
	for _, name := range usual[kind] {
		if slices.Contains(there, name) {
			return name, nil
		}
	}
	switch len(there) {
	case 0:
		return "", protocol.Invalid(field, "There is no %s that this API token can use on %s.%s", what, node, remedy(kind))
	case 1:
		return there[0], nil
	}
	return "", protocol.Invalid(field, "There is more than one %s on %s. Choose one in the connection: %s.", what, node, strings.Join(there, ", "))
}

func remedy(kind string) string {
	if kind == forImages {
		return " In Proxmox, under Datacenter → Storage, add Import to the content of a storage made of files, like local."
	}
	return ""
}

func keeping(all []store, content string) []string {
	out := []string{}
	for _, s := range all {
		if s.keeps(content) {
			out = append(out, s.Storage)
		}
	}
	return out
}

// place is where on a computer a server is made.
func (a account) place(ctx context.Context, node string, s *state) error {
	stores, err := a.stores(ctx, node)
	if err != nil {
		return err
	}
	bridges, err := a.bridges(ctx, node)
	if err != nil {
		return err
	}
	if s.Storage, err = picked("storage", a.storage, forDisks, node, keeping(stores, forDisks)); err != nil {
		return err
	}
	if s.Images, err = picked("images", a.images, forImages, node, keeping(stores, forImages)); err != nil {
		return err
	}
	s.Bridge, err = picked("bridge", a.bridge, "bridge", node, bridges)
	return err
}

// choices are the storages and the bridges of every computer that is on.
func (a account) choices(ctx context.Context, nodes []thing) (map[string][]contract.Choice, error) {
	found := map[string][]string{"storage": {}, "images": {}, "bridge": {}}
	for _, n := range nodes {
		if n.Status != "online" {
			continue
		}
		stores, err := a.stores(ctx, n.Node)
		if err != nil {
			return nil, err
		}
		bridges, err := a.bridges(ctx, n.Node)
		if err != nil {
			return nil, err
		}
		found["storage"] = append(found["storage"], keeping(stores, forDisks)...)
		found["images"] = append(found["images"], keeping(stores, forImages)...)
		found["bridge"] = append(found["bridge"], bridges...)
	}
	out := map[string][]contract.Choice{}
	for field, names := range found {
		slices.Sort(names)
		out[field] = []contract.Choice{}
		for _, name := range slices.Compact(names) {
			out[field] = append(out[field], contract.Choice{Value: name, Label: name})
		}
	}
	return out, nil
}

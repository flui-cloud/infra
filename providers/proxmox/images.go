package proxmox

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// Canonical publishes them for this use. Proxmox takes them only under a name
// that says what they are.
var published = map[string]string{
	"24.04": "https://cloud-images.ubuntu.com/releases/noble/release/ubuntu-24.04-server-cloudimg-amd64.img",
	"22.04": "https://cloud-images.ubuntu.com/releases/jammy/release/ubuntu-22.04-server-cloudimg-amd64.img",
}

func imageFor(i contract.Image) (file, address string, err error) {
	if address = published[i.Version]; i.OS != "ubuntu" || address == "" {
		return "", "", protocol.Invalid("image", "This module makes servers with Ubuntu 24.04 or 22.04.")
	}
	return "flui-ubuntu-" + i.Version + "-amd64.qcow2", address, nil
}

// fetched is when an image was last asked for. Several servers are often made
// together, and one download is enough for all of them.
var (
	fetched  = map[string]time.Time{}
	fetching sync.Mutex
)

func asksFirst(what string) bool {
	fetching.Lock()
	defer fetching.Unlock()
	if time.Since(fetched[what]) < 4*pace {
		return false
	}
	fetched[what] = time.Now()
	return true
}

// getImage has Proxmox download the image, unless it is there. It stays, for
// the next server.
func getImage(ctx context.Context, a account, op *making) (steps.Next, error) {
	const doing = "Downloading the image of the system"
	file, address, err := imageFor(op.Params.Image)
	if err != nil {
		return steps.Next{}, err
	}
	node, storage := op.State.Node, op.State.Images
	path := onNode(node) + "/storage/" + url.PathEscape(storage)
	idle, err := quiet(ctx, a, op, node, url.Values{"typefilter": {"download"}})
	if err != nil && !says(err, fetchedAlready) {
		return steps.Next{}, err
	}
	all, err := read[[]struct {
		ID string `json:"volid"`
	}](ctx, a, path+"/content", url.Values{"content": {forImages}})
	if err != nil {
		return steps.Next{}, err
	}
	for _, one := range all {
		if strings.HasSuffix(one.ID, "/"+file) {
			return steps.Go("reserve"), nil
		}
	}
	if !idle || !asksFirst(a.base+path+file) {
		return within(downloading, doing), nil
	}
	_, err = asking(ctx, a, op, http.MethodPost, path+"/download-url", url.Values{"content": {forImages}, "filename": {file}, "url": {address}}, doing)
	return within(downloading, doing), err
}

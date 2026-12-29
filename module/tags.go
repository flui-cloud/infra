package module

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// Some providers give a thing a few tags of 256 characters, and are strict on
// how they are called. The labels that say whose it is have their own; all the
// others are packed in as few as they need.
const (
	packedTag = "flui-labels-"
	maxPacked = 5
	maxTag    = 256
)

var plainly = []string{contract.LabelManagedBy, contract.LabelInstallation, contract.LabelKey, contract.LabelRole}

// Tags are the labels as such a provider takes them.
func Tags(labels contract.Labels) (map[string]string, error) {
	out, rest := map[string]string{}, url.Values{}
	for k, v := range labels {
		if slices.Contains(plainly, k) {
			out[k] = v
			if len(v) > maxTag {
				return nil, protocol.Invalid("labels", "The label %s is longer than the %d characters this provider takes.", k, maxTag)
			}
			continue
		}
		rest.Set(k, v)
	}
	packed := ""
	if len(rest) > 0 {
		packed = rest.Encode()
	}
	if over := len(packed) - maxPacked*maxTag; over > 0 {
		return nil, protocol.Invalid("labels", "The labels are too long for this provider by %d characters.", over)
	}
	for n := 1; packed != ""; n++ {
		cut := min(len(packed), maxTag)
		out[packedTag+strconv.Itoa(n)], packed = packed[:cut], packed[cut:]
	}
	return out, nil
}

// Untagged reads them back. hidden are the tags a module keeps for itself.
func Untagged(tags map[string]string, hidden ...string) contract.Labels {
	out, packed := contract.Labels{}, ""
	for n := 1; n <= maxPacked; n++ {
		packed += tags[packedTag+strconv.Itoa(n)]
	}
	for k, v := range tags {
		if !strings.HasPrefix(k, packedTag) && !slices.Contains(hidden, k) {
			out[k] = v
		}
	}
	rest, err := url.ParseQuery(packed)
	if err == nil {
		for k := range rest {
			out[k] = rest.Get(k)
		}
	}
	return out
}

package vultr

import (
	"maps"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
)

// maxText is the line Vultr takes. Only its servers have tags: for everything
// else the labels go there.
const maxText = 255

func text(name string, labels contract.Labels) (string, error) {
	return module.Marked(name, labels, maxText)
}

func marked(line string) (string, contract.Labels) { return module.Unmarked(line) }

func tags(labels contract.Labels) []string {
	out := []string{}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		out = append(out, k+"="+labels[k])
	}
	return out
}

func untagged(tags []string) contract.Labels {
	out := contract.Labels{}
	for _, t := range tags {
		k, v, _ := strings.Cut(t, "=")
		out[k] = v
	}
	return out
}

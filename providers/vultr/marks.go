package vultr

import (
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// Only servers have tags at Vultr. Everything else has one line of text, so
// its labels go there, after the name.
const (
	opening = " [flui "
	closing = "]"
	maxText = 255
)

// short keeps the line within what Vultr takes.
var short = map[string]string{contract.LabelInstallation: "i", contract.LabelKey: "k", contract.LabelRole: "r"}

var long = func() map[string]string {
	out := map[string]string{}
	for k, v := range short {
		out[v] = k
	}
	return out
}()

// text is a name with its labels. managed-by is said by the mark itself.
func text(name string, labels contract.Labels) (string, error) {
	parts := []string{}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		if k == contract.LabelManagedBy && labels[k] == contract.ManagedByFlui {
			continue
		}
		key := short[k]
		if key == "" {
			key = escaped(k)
		}
		parts = append(parts, key+"="+escaped(labels[k]))
	}
	out := strings.TrimSpace(name) + opening + strings.Join(parts, " ") + closing
	if len(out) > maxText {
		return "", protocol.Invalid("labels", "The name and the labels of %q are too long for Vultr by %d characters.", name, len(out)-maxText)
	}
	return out, nil
}

// escaped keeps what separates one label from the next out of them.
func escaped(s string) string {
	return strings.NewReplacer("%2F", "/", "%3A", ":").Replace(url.QueryEscape(s))
}

// marked reads the line back. A line without the mark has a name only.
func marked(line string) (string, contract.Labels) {
	at := strings.LastIndex(line, opening)
	if at < 0 || !strings.HasSuffix(line, closing) {
		return line, contract.Labels{}
	}
	labels := contract.Labels{contract.LabelManagedBy: contract.ManagedByFlui}
	for _, part := range strings.Fields(line[at+len(opening) : len(line)-len(closing)]) {
		k, v, _ := strings.Cut(part, "=")
		value, err := url.QueryUnescape(v)
		if err != nil {
			return line, contract.Labels{}
		}
		if full := long[k]; full != "" {
			k = full
		} else if k, err = url.QueryUnescape(k); err != nil {
			return line, contract.Labels{}
		}
		labels[k] = value
	}
	return line[:at], labels
}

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

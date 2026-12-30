package module

import (
	"encoding/base64"
	"encoding/hex"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// Some providers give a thing one line of text and no labels, or labels too
// narrow for Flui's. The labels then go in that line, after the name.
const (
	opening = " [flui "
	closing = "]"
	// Neither sign is ever in an escaped value.
	repeated = "@"
	packedID = "!"
)

// short keeps the line within what a provider takes.
var short = map[string]string{
	contract.LabelInstallation: "i", contract.LabelKey: "k", contract.LabelRole: "r",
	"flui-resource-type": "t", "flui-cluster-id": "c", "flui-cluster-name": "cn",
	"flui-firewall-id": "f", "flui-node-id": "n", "flui-node-type": "nt",
	"flui-vnet-id": "v", "flui-vnet-name": "vn", "flui-environment": "e",
}

var long = func() map[string]string {
	out := map[string]string{}
	for k, v := range short {
		out[v] = k
	}
	return out
}()

// Marked is a name with its labels, in at most as many characters as given.
// managed-by is said by the mark itself. What the labels repeat of the name is
// left out only when the line would not fit: a name changed by hand at the
// provider would change them too.
func Marked(name string, labels contract.Labels, most int) (string, error) {
	name = strings.TrimSpace(name)
	out := line(name, labels, false)
	if len(out) > most {
		out = line(name, labels, true)
	}
	if len(out) > most {
		return "", protocol.Invalid("labels", "The name and the labels of %q are too long by %d characters.", name, len(out)-most)
	}
	return out, nil
}

func line(name string, labels contract.Labels, tight bool) string {
	parts := []string{}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		if k == contract.LabelManagedBy && labels[k] == contract.ManagedByFlui {
			continue
		}
		key := short[k]
		if key == "" {
			key = escaped(k)
		}
		if long[k] != "" {
			key = "%" + hex.EncodeToString([]byte(k[:1])) + k[1:]
		}
		pieces := strings.Split(labels[k], "/")
		for i, piece := range pieces {
			pieces[i] = packed(name, piece, tight)
		}
		parts = append(parts, key+"="+strings.Join(pieces, "/"))
	}
	return name + opening + strings.Join(parts, " ") + closing
}

// Flui's identifiers, and the digest its keys end with.
var id = regexp.MustCompile(`^(.*?)([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{40})$`)

func packed(name, piece string, tight bool) string {
	if found := id.FindStringSubmatch(piece); found != nil {
		raw, _ := hex.DecodeString(strings.ReplaceAll(found[2], "-", ""))
		return escaped(found[1]) + packedID + base64.RawURLEncoding.EncodeToString(raw)
	}
	if tight {
		same := 0
		for same < min(len(name), len(piece)) && name[same] == piece[same] {
			same++
		}
		if tighter := repeated + strconv.Itoa(same) + "." + escaped(piece[same:]); len(tighter) < len(escaped(piece)) {
			return tighter
		}
	}
	return escaped(piece)
}

func unpacked(name, piece string) (string, bool) {
	if before, coded, is := strings.Cut(piece, packedID); is {
		raw, err := base64.RawURLEncoding.DecodeString(coded)
		start, bad := url.QueryUnescape(before)
		if err != nil || bad != nil {
			return "", false
		}
		h := hex.EncodeToString(raw)
		switch len(raw) {
		case 16:
			return start + strings.Join([]string{h[:8], h[8:12], h[12:16], h[16:20], h[20:]}, "-"), true
		case 20:
			return start + h, true
		}
		return "", false
	}
	start := ""
	if coded, is := strings.CutPrefix(piece, repeated); is {
		count, rest, _ := strings.Cut(coded, ".")
		same, err := strconv.Atoi(count)
		if err != nil || same < 0 || same > len(name) {
			return "", false
		}
		start, piece = name[:same], rest
	}
	rest, err := url.QueryUnescape(piece)
	return start + rest, err == nil
}

// escaped keeps what separates one label from the next out of them.
func escaped(s string) string {
	return strings.NewReplacer("%2F", "/", "%3A", ":").Replace(url.QueryEscape(s))
}

// Unmarked reads the line back. A line without the mark has a name only.
func Unmarked(line string) (string, contract.Labels) {
	at := strings.LastIndex(line, opening)
	if at < 0 || !strings.HasSuffix(line, closing) {
		return line, contract.Labels{}
	}
	name, labels := line[:at], contract.Labels{contract.LabelManagedBy: contract.ManagedByFlui}
labels:
	for _, part := range strings.Fields(line[at+len(opening) : len(line)-len(closing)]) {
		k, v, _ := strings.Cut(part, "=")
		pieces := strings.Split(v, "/")
		for i, piece := range pieces {
			whole, ok := unpacked(name, piece)
			if !ok && strings.HasPrefix(piece, repeated) {
				// The name was changed by hand: only what it said is lost.
				continue labels
			}
			if !ok {
				return line, contract.Labels{}
			}
			pieces[i] = whole
		}
		if full := long[k]; full != "" {
			k = full
		} else if whole, err := url.QueryUnescape(k); err == nil {
			k = whole
		} else {
			return line, contract.Labels{}
		}
		labels[k] = strings.Join(pieces, "/")
	}
	return name, labels
}

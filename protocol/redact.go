package protocol

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const (
	mask            = "[redacted]"
	minSecretLength = 6
)

// redactor removes every secret it has been given from anything written out.
type redactor struct {
	mu     sync.RWMutex
	known  map[string]struct{}
	values []string
}

func newRedactor() *redactor { return &redactor{known: map[string]struct{}{}} }

func (r *redactor) learn(c *Connection) {
	if c == nil {
		return
	}
	r.learn(c.ObjectStorage)
	r.mu.Lock()
	defer r.mu.Unlock()
	added := false
	for _, secret := range c.Secrets {
		for _, form := range forms(secret) {
			if _, ok := r.known[form]; ok || len(form) < minSecretLength {
				continue
			}
			r.known[form] = struct{}{}
			r.values = append(r.values, form)
			added = true
		}
	}
	if added {
		sort.Slice(r.values, func(i, j int) bool { return len(r.values[i]) > len(r.values[j]) })
	}
}

// Redact removes the secrets of a connection from a text.
func Redact(c *Connection, text string) string {
	r := newRedactor()
	r.learn(c)
	return string(r.clean([]byte(text)))
}

// forms lists the ways a secret can show up in a message: as it is, escaped in
// JSON, escaped in a URL, encoded in base64, or one line at a time. A file with
// a secret inside gives that one away too, which is shorter than its line.
func forms(secret string) []string {
	out := []string{secret, url.QueryEscape(secret), url.PathEscape(secret),
		base64.StdEncoding.EncodeToString([]byte(secret))}
	if quoted, err := json.Marshal(secret); err == nil {
		out = append(out, string(quoted[1:len(quoted)-1]))
	}
	if strings.Contains(secret, "\n") {
		for line := range strings.SplitSeq(secret, "\n") {
			if line = strings.TrimSpace(line); len(line) >= 16 && !strings.HasPrefix(line, "-----") {
				out = append(out, line)
			}
			if inner := named(line); inner != "" {
				out = append(out, forms(inner)...)
			}
		}
	}
	for _, found := range inside.FindAllStringSubmatch(secret, -1) {
		out = append(out, forms(named(found[0]))...)
	}
	return out
}

// inside is a name with its value where a file has more than one on a line.
var inside = regexp.MustCompile(`(?i)["']?\w*(?:secret|password)\w*["']?\s*:\s*("(?:[^"\\]|\\.)*"|'[^']*'|[^\s"',{}]+)`)

var naming = regexp.MustCompile(`(?i)^(?:export\s+|-\s+)?["']?\w*(?:secret|password)\w*["']?\s*[:=]\s*(.+)$`)

// named is the value of a line like "password: value", without what goes around
// it.
func named(line string) string {
	found := naming.FindStringSubmatch(strings.TrimSpace(line))
	if found == nil {
		return ""
	}
	value := strings.TrimSpace(strings.TrimSuffix(found[1], ","))
	if value == "" {
		return ""
	}
	if q := value[:1]; q == `"` || q == "'" {
		if end := strings.LastIndex(value, q); end > 0 {
			value = value[1:end]
		}
		if q == `"` {
			value = strings.NewReplacer(`\"`, `"`, `\$`, "$", "\\`", "`", `\\`, `\`).Replace(value)
		}
		return value
	}
	before, _, _ := strings.Cut(value, " #")
	return strings.TrimSpace(before)
}

func (r *redactor) clean(b []byte) []byte {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.values) == 0 {
		return b
	}
	s := string(b)
	for _, v := range r.values {
		s = strings.ReplaceAll(s, v, mask)
	}
	return []byte(s)
}

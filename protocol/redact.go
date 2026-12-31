package protocol

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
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
// JSON, escaped in a URL, encoded in base64, or one line at a time.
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
		}
	}
	return out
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

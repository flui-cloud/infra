// Package aws speaks to Amazon Web Services: signed requests, the XML of EC2
// and IAM, and the JSON of the other services.
package aws

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Key is an access key. Session is there only for a temporary one.
type Key struct{ ID, Secret, Session string }

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func mac(key []byte, text string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(text))
	return h.Sum(nil)
}

// Sign adds the headers of Signature Version 4 to the ones given.
func (k Key) Sign(method string, u *url.URL, head map[string]string, body []byte, service, region string, now time.Time) {
	at := now.UTC().Format("20060102T150405Z")
	head["X-Amz-Date"] = at
	if k.Session != "" {
		head["X-Amz-Security-Token"] = k.Session
	}
	signed := map[string]string{"host": u.Host}
	for name, value := range head {
		signed[strings.ToLower(name)] = strings.TrimSpace(value)
	}
	names := []string{}
	for name := range signed {
		names = append(names, name)
	}
	slices.Sort(names)
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	// AWS wants a space as %20 where Go writes a plus sign.
	lines := []string{method, path, strings.ReplaceAll(u.Query().Encode(), "+", "%20")}
	for _, name := range names {
		lines = append(lines, name+":"+signed[name])
	}
	list := strings.Join(names, ";")
	lines = append(lines, "", list, sum(body))
	scope := strings.Join([]string{at[:8], region, service, "aws4_request"}, "/")
	text := strings.Join([]string{"AWS4-HMAC-SHA256", at, scope, sum([]byte(strings.Join(lines, "\n")))}, "\n")
	key := mac(mac(mac(mac([]byte("AWS4"+k.Secret), at[:8]), region), service), "aws4_request")
	head["Authorization"] = "AWS4-HMAC-SHA256 Credential=" + k.ID + "/" + scope + ", SignedHeaders=" + list + ", Signature=" + hex.EncodeToString(mac(key, text))
}

// Package rest is what the modules share when they speak to a provider.
package rest

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flui-cloud/infra/protocol"
)

const maxSaid = 300

// Web is the client every module sends with, its own or its library's.
var Web = &http.Client{
	Timeout: 55 * time.Second,
	// A redirect would carry the credential to an address nobody named.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Private says a credential can be sent there: encrypted, or not leaving this
// computer.
func Private(address string) bool {
	u, err := url.Parse(address)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http" && u.Hostname() == "127.0.0.1")
}

// Hosts are the names in these addresses, once each. A number needs no lookup.
func Hosts(addresses ...string) []string {
	var out []string
	for _, address := range addresses {
		u, err := url.Parse(strings.TrimSpace(address))
		if err != nil || u.Hostname() == "" || net.ParseIP(u.Hostname()) != nil {
			continue
		}
		if name := strings.ToLower(u.Hostname()); !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// Unreached is for a call that got no answer to read.
func Unreached(err error) error {
	return protocol.Errorf(protocol.Unavailable, "The provider could not be reached.").From("", reason(err))
}

// reason keeps the address out: it can carry a project id.
func reason(err error) string {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err.Error()
	}
	return err.Error()
}

// Short cuts what a provider said to a length worth showing.
func Short(message string) string {
	if len(message) > maxSaid {
		return strings.ToValidUTF8(message[:maxSaid], "")
	}
	return message
}

// Wait is how long the provider asked to wait, or zero.
func Wait(head http.Header) time.Duration {
	if n, err := strconv.Atoi(head.Get("Retry-After")); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return 0
}

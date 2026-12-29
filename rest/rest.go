// Package rest sends one JSON request to a provider.
package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/flui-cloud/infra/protocol"
)

const (
	maxAnswer = 32 << 20
	maxSaid   = 300
)

// Web is the client every module sends with, its own or its library's.
var Web = &http.Client{
	Timeout: 55 * time.Second,
	// A redirect would carry the credential to an address nobody named.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Request is one call. Refused turns an answer of 300 or more into an error.
type Request struct {
	Method, URL string
	Head        map[string]string
	Body, Out   any
	Refused     func(res *http.Response, raw []byte) error
}

func Send(ctx context.Context, r Request) (http.Header, error) {
	var reader io.Reader
	if r.Body != nil {
		b, err := json.Marshal(r.Body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, reader)
	if err != nil {
		return nil, protocol.Invalid("address", "The address of the provider is not valid.")
	}
	req.Header.Set("Accept", "application/json")
	if r.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range r.Head {
		req.Header.Set(k, v)
	}
	res, err := Web.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, Unreached(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return nil, protocol.Errorf(protocol.Unavailable, "The provider's answer was cut short.")
	}
	if res.StatusCode >= 300 {
		return nil, r.Refused(res, raw)
	}
	// Some actions are accepted with nothing in the answer.
	if r.Out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return res.Header, nil
	}
	if err := json.Unmarshal(raw, r.Out); err != nil {
		return nil, protocol.Errorf(protocol.Unavailable, "The provider's answer could not be read.")
	}
	return res.Header, nil
}

// Private says a credential can be sent there: encrypted, or not leaving this
// computer.
func Private(address string) bool {
	u, err := url.Parse(address)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http" && u.Hostname() == "127.0.0.1")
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

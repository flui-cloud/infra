package vultr

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const (
	pageSize = 500
	maxHeard = 64 << 10
)

// heard is what came back for one call. The library keeps neither the status
// nor the kind of a failure.
type heard struct {
	err     error
	status  int
	head    http.Header
	message string
}

type hearing struct{}

// listening fills in the heard of a call, and refuses an answer that is not
// JSON: the library would take it for an empty one.
type listening struct{ next http.RoundTripper }

func (l listening) RoundTrip(r *http.Request) (*http.Response, error) {
	h, _ := r.Context().Value(hearing{}).(*heard)
	if h == nil {
		h = &heard{}
	}
	res, err := l.next.RoundTrip(r)
	if err != nil {
		h.err = err
		return nil, err
	}
	h.status, h.head = res.StatusCode, res.Header
	if res.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, maxHeard))
		_ = res.Body.Close()
		res.Body = io.NopCloser(bytes.NewReader(body))
		var said struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &said) == nil {
			h.message = rest.Short(said.Error)
		}
		return res, nil
	}
	kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	switch {
	case kind == "application/json":
		// The library compares the whole header.
		res.Header.Set("Content-Type", kind)
	case res.StatusCode != http.StatusNoContent && res.ContentLength != 0:
		_ = res.Body.Close()
		return nil, unreadable()
	}
	return res, nil
}

var web = &http.Client{Timeout: rest.Web.Timeout, CheckRedirect: rest.Web.CheckRedirect, Transport: listening{&paced{next: http.DefaultTransport}}}

// signed adds the key to every call.
type signed struct {
	token string
	next  http.RoundTripper
}

func (s signed) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+s.token)
	return s.next.RoundTrip(r)
}

type account struct {
	*govultr.Client
	token string
}

// open never lets the library repeat a call: whether to send one again is
// decided by who knows what the first one may have made. The rate is that of
// Vultr itself, not of another address.
func open(c *protocol.Connection) (account, error) {
	var a account
	if c != nil {
		a.token = strings.TrimSpace(c.Secrets["token"])
	}
	if a.token == "" {
		return a, protocol.Errorf(protocol.InvalidCredentials, "Vultr needs an API key.")
	}
	if strings.ContainsFunc(a.token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return a, protocol.Errorf(protocol.InvalidCredentials, "This is not an API key of Vultr.")
	}
	client := *web
	address := strings.TrimRight(c.Settings["address"], "/")
	if address != "" {
		client.Transport = listening{http.DefaultTransport}
	}
	client.Transport = signed{a.token, client.Transport}
	a.Client = govultr.NewClient(&client)
	a.SetRetryLimit(0)
	a.SetUserAgent("flui-provider-vultr/" + version)
	if address != "" && (!rest.Private(address) || a.SetBaseURL(address) != nil) {
		return a, protocol.Invalid("address", "The address of Vultr has to start with https.")
	}
	return a, nil
}

func unreadable() *protocol.Error {
	return protocol.Errorf(protocol.Unavailable, "Vultr's answer could not be read.")
}

func missing(what string) *protocol.Error {
	return protocol.Errorf(protocol.NotFound, "There is no %s with that id at Vultr.", what)
}

// told runs one call and explains how it failed.
func told(ctx context.Context, call func(ctx context.Context) error) error {
	h := &heard{}
	if err := call(context.WithValue(ctx, hearing{}, h)); err != nil {
		return refusal(ctx, h)
	}
	return nil
}

// asked is told for a call that answers something.
func asked[T any](ctx context.Context, call func(ctx context.Context) (*T, *http.Response, error)) (*T, error) {
	var out *T
	err := told(ctx, func(ctx context.Context) (err error) {
		out, _, err = call(ctx)
		return err
	})
	if err == nil && out == nil {
		return nil, unreadable()
	}
	return out, err
}

var aUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// one reads a single thing. Vultr takes an id that is not one for another
// address, so it is not even asked.
func one[T any](ctx context.Context, id, what string, get func(ctx context.Context, id string) (*T, *http.Response, error)) (*T, error) {
	if !aUUID.MatchString(id) {
		return nil, missing(what)
	}
	return asked(ctx, func(ctx context.Context) (*T, *http.Response, error) { return get(ctx, id) })
}

// every follows a list to its end.
func every[T any](ctx context.Context, list func(ctx context.Context, o *govultr.ListOptions) ([]T, *govultr.Meta, *http.Response, error)) ([]T, error) {
	all, o := []T{}, &govultr.ListOptions{PerPage: pageSize}
	for {
		var page []T
		var meta *govultr.Meta
		err := told(ctx, func(ctx context.Context) (err error) {
			page, meta, _, err = list(ctx, o)
			return err
		})
		if err != nil {
			return nil, err
		}
		// Without this there may be more that nobody would know of.
		if meta == nil || meta.Links == nil {
			return nil, unreadable()
		}
		all = append(all, page...)
		next := meta.Links.Next
		if next == "" {
			return all, nil
		}
		if next == o.Cursor {
			return nil, unreadable()
		}
		o.Cursor = next
	}
}

var (
	aboutAddress = regexp.MustCompile(`(?i)\bip\b|allow ?list|white ?list`)
	aboutLimit   = regexp.MustCompile(`(?i)maximum|limit|quota|exceed|more than \d`)
	aboutRoom    = regexp.MustCompile(`(?i)(plan|region|location|server)\b.*\b(unavailable|not available)|out of stock|sold out|capacity`)
	aboutTiming  = regexp.MustCompile(`(?i)locked|pending|in progress|currently|try again|not ready`)
)

func refusal(ctx context.Context, h *heard) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case h.err != nil:
		return rest.Unreached(h.err)
	case h.status < 400:
		return unreadable()
	}
	return worded(h).From("", h.message)
}

// worded reads what Vultr said, because its statuses alone do not tell a
// limit from a mistake.
func worded(h *heard) *protocol.Error {
	switch h.status {
	case 401, 403:
		if aboutAddress.MatchString(h.message) {
			return protocol.Errorf(protocol.AccessBlocked, "Vultr does not accept this API key from here. Add this address in Vultr, under API Access, Access Control List. It said: %s", h.message)
		}
		if h.status == 401 {
			return protocol.Errorf(protocol.InvalidCredentials, "Vultr refused the API key.")
		}
		return protocol.Errorf(protocol.PermissionDenied, "This API key may not do that. Its user in Vultr needs the permission.")
	case 404:
		return protocol.Errorf(protocol.NotFound, "There is nothing with that id at Vultr.")
	case 429:
		return protocol.Errorf(protocol.RateLimited, "Vultr asked to slow down.").After(max(rest.Wait(h.head), time.Second))
	}
	if h.message == "" || h.status > 500 {
		return protocol.Errorf(protocol.Unavailable, "Vultr had a problem.")
	}
	var e *protocol.Error
	switch {
	case aboutRoom.MatchString(h.message):
		e = protocol.Errorf(protocol.Capacity, "Vultr has no room for this right now.")
	case aboutLimit.MatchString(h.message):
		e = protocol.Errorf(protocol.Quota, "This Vultr account has reached a limit.")
		e.Limit = h.message
	case aboutTiming.MatchString(h.message):
		e = protocol.Errorf(protocol.Conflict, "Vultr cannot do that while something else is going on.")
		e.Retryable = true
	case h.status >= 500:
		return protocol.Errorf(protocol.Unavailable, "Vultr had a problem.")
	case h.status == 409:
		e = protocol.Errorf(protocol.Conflict, "Vultr cannot do that the way things are now.")
	default:
		e = protocol.Errorf(protocol.InvalidRequest, "Vultr did not accept the request.")
	}
	e.Message += " It said: " + h.message
	return e
}

func moment(text string) *time.Time {
	t, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return nil
	}
	return &t
}

func since(text string) time.Time {
	if t := moment(text); t != nil {
		return *t
	}
	return time.Time{}
}

func at(id, region string) contract.Ref { return contract.Ref{ID: id, Location: region} }

// read is the body of an answer the library already went through.
func read(res *http.Response) []byte {
	if res == nil {
		return nil
	}
	body, _ := io.ReadAll(res.Body)
	return body
}

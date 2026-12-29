package hetzner

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const pageSize = 50

// wordless is a refusal that carries nothing to read, as a gateway in front of
// Hetzner sends. The library would drop its status.
type wordless struct {
	status int
	head   http.Header
}

func (w *wordless) Error() string { return "status " + strconv.Itoa(w.status) }

type listening struct{}

func (listening) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := http.DefaultTransport.RoundTrip(r)
	if err != nil || res.StatusCode < 400 || strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		return res, err
	}
	_ = res.Body.Close()
	return nil, &wordless{res.StatusCode, res.Header}
}

var web = &http.Client{Timeout: rest.Web.Timeout, CheckRedirect: rest.Web.CheckRedirect, Transport: listening{}}

// open never lets the library repeat a call: whether to send one again is
// decided by who knows what the first one may have made.
func open(c *protocol.Connection) (*hcloud.Client, error) {
	token := token(c)
	if token == "" {
		return nil, protocol.Errorf(protocol.InvalidCredentials, "Hetzner needs an API token.")
	}
	if strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return nil, protocol.Errorf(protocol.InvalidCredentials, "This is not an API token of Hetzner.")
	}
	address := strings.TrimRight(c.Settings["address"], "/")
	if address == "" {
		address = hcloud.Endpoint
	}
	if !rest.Private(address) {
		return nil, protocol.Invalid("address", "The address of Hetzner has to start with https.")
	}
	return hcloud.NewClient(hcloud.WithToken(token), hcloud.WithEndpoint(address), hcloud.WithHTTPClient(web),
		hcloud.WithRetryOpts(hcloud.RetryOpts{MaxRetries: 0})), nil
}

func token(c *protocol.Connection) string { return strings.TrimSpace(c.Secrets["token"]) }

func nothing() *protocol.Error {
	return protocol.Errorf(protocol.NotFound, "There is nothing with that id at Hetzner.")
}

// one reads a single thing by its number.
func one[T any](ctx context.Context, ref contract.Ref, get func(context.Context, int64) (*T, *hcloud.Response, error)) (*T, error) {
	n, err := strconv.ParseInt(ref.ID, 10, 64)
	if err != nil {
		return nil, nothing()
	}
	found, _, err := get(ctx, n)
	if err != nil {
		return nil, refusal(ctx, err)
	}
	if found == nil {
		return nil, nothing()
	}
	return found, nil
}

func all[T any](ctx context.Context, found []T, err error) ([]T, error) {
	if err != nil {
		return nil, refusal(ctx, err)
	}
	return found, nil
}

func chosen(labels contract.Labels) hcloud.ListOpts {
	parts := []string{}
	for k, v := range labels {
		parts = append(parts, k+"=="+v)
	}
	slices.Sort(parts)
	return hcloud.ListOpts{LabelSelector: strings.Join(parts, ","), PerPage: pageSize}
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

func labels(l map[string]string) contract.Labels {
	if l == nil {
		return contract.Labels{}
	}
	return l
}

func moment(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func address(ip net.IP) string {
	if ip == nil {
		return ""
	}
	return ip.String()
}

func network(n *net.IPNet) string {
	if n == nil {
		return ""
	}
	return n.String()
}

func place(l *hcloud.Location) string {
	if l == nil {
		return ""
	}
	return l.Name
}

// unsaid is a failure Hetzner did not put in its own words.
func unsaid(err error) error {
	if errors.Is(err, hcloud.ErrStatusCode) {
		return protocol.Errorf(protocol.Unavailable, "Hetzner had a problem.").From("", err.Error())
	}
	var sent *url.Error
	if errors.As(err, &sent) {
		return rest.Unreached(err)
	}
	return protocol.Errorf(protocol.Unavailable, "Hetzner's answer could not be read.")
}

func refusal(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	status, head := 0, http.Header{}
	var said hcloud.Error
	var mute *wordless
	switch {
	case errors.As(err, &said):
		if r := said.Response(); r != nil && r.Response != nil {
			status, head = r.StatusCode, r.Header
		}
	case errors.As(err, &mute):
		status, head = mute.status, mute.head
	default:
		return unsaid(err)
	}
	code, message := string(said.Code), rest.Short(said.Message)
	var e *protocol.Error
	switch {
	case status == 401:
		e = protocol.Errorf(protocol.InvalidCredentials, "Hetzner refused the API token.")
	case said.Code == hcloud.ErrorCodeResourceLimitExceeded:
		e = protocol.Errorf(protocol.Quota, "This Hetzner project has reached a limit.")
		e.Limit = message
	case said.Code == hcloud.ErrorCodeResourceUnavailable || said.Code == hcloud.ErrorCodePlacementError:
		e = protocol.Errorf(protocol.Capacity, "Hetzner has no room for this right now.")
	case said.Code == hcloud.ErrorCodeMaintenance:
		e = protocol.Errorf(protocol.Unavailable, "Hetzner is doing maintenance there.")
	case said.Code == hcloud.ErrorCodeProtected:
		e = protocol.Errorf(protocol.Conflict, "This is protected at Hetzner. Remove the protection there first.")
	case status == 403:
		e = protocol.Errorf(protocol.PermissionDenied, "This API token may not do that. A token that can read and write is needed.")
	case status == 404:
		e = nothing()
	case status == 429:
		e = protocol.Errorf(protocol.RateLimited, "Hetzner asked to slow down.")
		if d := wait(head); d > 0 {
			e = e.After(d)
		}
	case status == 409 || status == 423:
		e = protocol.Errorf(protocol.Conflict, "Hetzner cannot do that while something else is going on.")
		e.Retryable = said.Code != hcloud.ErrorCodeUniquenessError && said.Code != hcloud.ErrorCodeResourceLocked
	case status == 400 || status == 422:
		e = protocol.Errorf(protocol.InvalidRequest, "Hetzner did not accept the request.")
	default:
		e = protocol.Errorf(protocol.Unavailable, "Hetzner had a problem.")
	}
	if message != "" && (e.Code == protocol.InvalidRequest || e.Code == protocol.Conflict) {
		e.Message += " It said: " + message
	}
	return e.From(code, message)
}

// wait reads when calls are allowed again, which Hetzner gives as a moment.
func wait(head http.Header) time.Duration {
	if d := rest.Wait(head); d > 0 {
		return d
	}
	if at, err := strconv.ParseInt(head.Get("RateLimit-Reset"), 10, 64); err == nil {
		return min(max(time.Until(time.Unix(at, 0)), time.Second), time.Minute)
	}
	return 0
}

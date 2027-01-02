package ovh

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"

	ovhapi "github.com/ovh/go-ovh/ovh"

	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

// api is OVHcloud's own, which keeps the domains. OpenStack knows nothing of
// them, and its user does not sign in here.
type api struct {
	*ovhapi.Client
	// signing is held while a request is signed: the library is not made for
	// several at once.
	signing *sync.Mutex
}

func openAPI(c *protocol.Connection) (api, error) {
	var key [3]string
	for i, f := range domainKey {
		value := ""
		if c != nil {
			value = strings.TrimSpace(c.Settings[f.Key])
			if f.Secret {
				value = strings.TrimSpace(c.Secrets[f.Key])
			}
		}
		if value == "" {
			return api{}, protocol.Invalid(f.Key, "The key for the domains at OVHcloud is not complete: the %s is missing.", strings.ToLower(f.Label))
		}
		if strings.ContainsFunc(value, func(r rune) bool { return r <= ' ' || r > '~' }) {
			return api{}, protocol.Errorf(protocol.InvalidCredentials, "This is not the %s of a key of OVHcloud.", strings.ToLower(f.Label))
		}
		key[i] = value
	}
	address := strings.TrimRight(setting(c, "address", ovhapi.OvhEU), "/")
	if !rest.Private(address) {
		return api{}, protocol.Invalid("address", "The address of OVHcloud has to start with https.")
	}
	client, err := ovhapi.NewClient(address, key[0], key[1], key[2])
	if err != nil {
		return api{}, protocol.Errorf(protocol.Internal, "The library of OVHcloud could not be started.").From("", err.Error())
	}
	web := *rest.Web
	client.Client, client.Timeout, client.UserAgent = &web, web.Timeout, "flui-provider-ovh/"+version
	return api{client, &sync.Mutex{}}, nil
}

func (a api) call(ctx context.Context, method, path string, in, out any) error {
	a.signing.Lock()
	req, err := a.NewRequest(method, path, in, true)
	a.signing.Unlock()
	if err != nil {
		return refusal(err, nil)
	}
	res, err := rest.Web.Do(req.WithContext(ctx))
	if err != nil {
		return refusal(err, nil)
	}
	if err = a.UnmarshalResponse(res, out); err != nil {
		return refusal(err, res.Header)
	}
	return nil
}

var (
	notGranted = regexp.MustCompile(`(?i)not been granted`)
	wrongKey   = regexp.MustCompile(`(?i)application key|credential|signature`)
)

// refusal explains a call that failed. OVHcloud answers a wrong key and a
// missing right with the same status.
func refusal(err error, head http.Header) error {
	var e *ovhapi.APIError
	if !errors.As(err, &e) {
		if head != nil {
			return protocol.Errorf(protocol.Unavailable, "OVHcloud's answer could not be read.")
		}
		return rest.Unreached(err)
	}
	said := func(code protocol.Code, message string) *protocol.Error {
		return protocol.Errorf(code, "%s", message).From(e.Class, rest.Short(e.Message))
	}
	message := rest.Short(e.Message)
	switch {
	case e.Code == http.StatusUnauthorized, (e.Code == http.StatusForbidden || e.Code == http.StatusBadRequest) && wrongKey.MatchString(message) && !notGranted.MatchString(message):
		return said(protocol.InvalidCredentials, "OVHcloud does not accept this key. Copy its three values again, or create another one.")
	case e.Code == http.StatusForbidden:
		return said(protocol.PermissionDenied, "This key may not do that at OVHcloud. Create it again with the rights that are already filled in by the link of the steps.")
	case e.Code == http.StatusNotFound:
		return said(protocol.NotFound, "OVHcloud does not have this.")
	case e.Code == http.StatusConflict:
		return said(protocol.Conflict, "OVHcloud refused the change: "+message)
	case e.Code == http.StatusTooManyRequests:
		limited := said(protocol.RateLimited, "OVHcloud asks to slow down.")
		limited.RetryAfterMs = rest.Wait(head).Milliseconds()
		return limited
	case e.Code >= 500 || e.Code < 400:
		return said(protocol.Unavailable, "OVHcloud could not answer.")
	}
	return said(protocol.InvalidRequest, "OVHcloud refused the change: "+message)
}

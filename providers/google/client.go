// Package google is the Google Cloud module: Compute Engine for servers,
// networks, firewalls, addresses and volumes, Cloud Billing for their prices,
// Cloud DNS for domains.
package google

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/cloudbilling/v1"
	"google.golang.org/api/compute/v1"
	"google.golang.org/api/dns/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

// account is one project of Google Cloud.
type account struct {
	*compute.Service
	billing *cloudbilling.APIService
	dns     *dns.Service
	project string
	who     string
}

var (
	signers  module.Remembered[oauth2.TokenSource]
	aProject = regexp.MustCompile(`^(?:[a-z0-9.-]+:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
)

// signer proves who is calling. The proof is signed here, so the key never
// leaves this computer and no address written in it is ever called.
func signer(key string) (oauth2.TokenSource, error) {
	return signers.Get(hash(key, 64), 24*time.Hour, func() (oauth2.TokenSource, error) {
		return google.JWTAccessTokenSourceWithScope([]byte(key), compute.ComputeScope, cloudbilling.CloudBillingReadonlyScope, dns.NdevClouddnsReadwriteScope)
	})
}

func open(c *protocol.Connection) (account, error) {
	var a account
	key := ""
	if c != nil {
		key = strings.TrimSpace(c.Secrets["serviceAccountKey"])
	}
	if key == "" {
		return a, protocol.Errorf(protocol.InvalidCredentials, "Google Cloud needs the key of a service account.")
	}
	var file struct {
		Type    string `json:"type"`
		Project string `json:"project_id"`
		Email   string `json:"client_email"`
	}
	if json.Unmarshal([]byte(key), &file) != nil || file.Type != "service_account" || file.Email == "" {
		return a, protocol.Errorf(protocol.InvalidCredentials, "This is not the key of a service account. It is the whole JSON file Google Cloud gives when the key is created.")
	}
	source, err := signer(key)
	if err != nil {
		return a, protocol.Errorf(protocol.InvalidCredentials, "The key of the service account could not be read. Paste the whole JSON file.")
	}
	a.project = cmp.Or(strings.TrimSpace(c.Settings["project"]), file.Project)
	if !aProject.MatchString(a.project) {
		return a, protocol.Invalid("project", "This is not the ID of a project of Google Cloud. It looks like my-project-123.")
	}
	address := strings.TrimRight(c.Settings["address"], "/")
	if address != "" && !rest.Private(address) {
		return a, protocol.Invalid("address", "The address of Google Cloud has to start with https.")
	}
	a.who = hash(address+"\n"+a.project+"\n"+key, 32)
	client := *rest.Web
	client.Transport = &oauth2.Transport{Source: source}
	return a, a.connect(&client, address)
}

func (a *account) connect(client *http.Client, address string) error {
	var err error
	if a.Service, err = compute.NewService(context.Background(), option.WithHTTPClient(client)); err != nil {
		return err
	}
	if a.billing, err = cloudbilling.NewService(context.Background(), option.WithHTTPClient(client)); err != nil {
		return err
	}
	if a.dns, err = dns.NewService(context.Background(), option.WithHTTPClient(client)); err != nil {
		return err
	}
	me := "flui-provider-google/" + version
	a.UserAgent, a.billing.UserAgent, a.dns.UserAgent = me, me, me
	if address != "" {
		a.BasePath, a.billing.BasePath, a.dns.BasePath = address+"/compute/v1/", address+"/", address+"/"
	}
	return nil
}

func hash(text string, n int) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:n]
}

func unreadable() *protocol.Error {
	return protocol.Errorf(protocol.Unavailable, "Google Cloud's answer could not be read.")
}

func missing(what string) *protocol.Error {
	return protocol.Errorf(protocol.NotFound, "There is no %s with that id at Google Cloud.", what)
}

// said explains a call that failed.
func said(err error) error {
	var known *protocol.Error
	var g *googleapi.Error
	var u *url.Error
	switch {
	case err == nil, errors.As(err, &known), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.As(err, &g):
		e := worded(g.Code, reasonOf(g), g.Message)
		if e.Code == protocol.RateLimited {
			_ = e.After(max(rest.Wait(g.Header), time.Second))
		}
		return e
	case errors.As(err, &u):
		return rest.Unreached(err)
	}
	return unreadable()
}

// reasonOf is the word Google has for a failure. The newer one, when there is
// one, says more.
func reasonOf(g *googleapi.Error) string {
	for _, d := range g.Details {
		if info, ok := d.(map[string]any); ok {
			if reason, _ := info["reason"].(string); reason != "" {
				return reason
			}
		}
	}
	if len(g.Errors) > 0 {
		return g.Errors[0].Reason
	}
	return ""
}

var (
	aboutProject    = regexp.MustCompile(`projects/[^/'"\s]+`)
	aboutAccount    = regexp.MustCompile(`[^\s'"]+@[^\s'"]+\.gserviceaccount\.com`)
	aboutPermission = regexp.MustCompile(`'?((?:compute|dns)\.[A-Za-z]+\.[A-Za-z]+)'? permission`)
)

// The words of Google, as plain makes them.
const (
	alreadyThere = "alreadyexists"
	alsoThere    = "resourcealreadyexists"
	notReady     = "resourcenotready"
	inUse        = "resourceinusebyanotherresource"
	alsoInUse    = "resourceinuse"
)

// plain makes one word of the two ways Google writes each reason.
func plain(reason string) string { return strings.ToLower(strings.ReplaceAll(reason, "_", "")) }

// worded is a refusal in Flui's terms. Google answers at once for some and
// only at the end of the work for others, in which case there is no status.
func worded(status int, reason, message string) *protocol.Error {
	message = aboutAccount.ReplaceAllString(aboutProject.ReplaceAllString(message, "projects/…"), "the service account")
	message = rest.Short(message)
	reason = plain(reason)
	e := meaning(status, reason, message)
	return e.From(reason, message)
}

func meaning(status int, reason, message string) *protocol.Error {
	switch reason {
	case "quotaexceeded", "limitexceeded":
		e := protocol.Errorf(protocol.Quota, "This project of Google Cloud has reached a limit. It said: %s", message)
		e.Limit = message
		return e
	case "ratelimitexceeded", "userratelimitexceeded":
		return protocol.Errorf(protocol.RateLimited, "Google Cloud asked to slow down.")
	case "zoneresourcepoolexhausted", "zoneresourcepoolexhaustedwithdetails", "resourcepoolexhausted", "stockout":
		return protocol.Errorf(protocol.Capacity, "Google Cloud has no room for this in that zone right now.")
	case alreadyThere, alsoThere, inUse, alsoInUse:
		return protocol.Errorf(protocol.Conflict, "Google Cloud cannot do that the way things are now. It said: %s", message)
	case notReady, "conditionnotmet":
		e := protocol.Errorf(protocol.Conflict, "Google Cloud cannot do that while something else is going on.")
		e.Retryable = true
		return e
	case "accessnotconfigured", "servicedisabled":
		return protocol.Errorf(protocol.PermissionDenied, "A service of Google Cloud that Flui needs is off in this project. It said: %s", message)
	case "billingdisabled", "billingnotenabled":
		return protocol.Errorf(protocol.PermissionDenied, "This project of Google Cloud has no active billing account.")
	}
	switch {
	case status == http.StatusUnauthorized:
		return protocol.Errorf(protocol.InvalidCredentials, "Google Cloud refused the key of the service account. It may have been deleted.")
	case status == http.StatusForbidden, reason == "permissionserror", reason == "forbidden":
		return denied(message)
	case status == http.StatusNotFound, reason == "resourcenotfound":
		return protocol.Errorf(protocol.NotFound, "There is nothing like that at Google Cloud. It said: %s", message)
	case status == http.StatusTooManyRequests:
		return protocol.Errorf(protocol.RateLimited, "Google Cloud asked to slow down.")
	case status == http.StatusConflict, status == http.StatusPreconditionFailed:
		return protocol.Errorf(protocol.Conflict, "Google Cloud cannot do that the way things are now. It said: %s", message)
	case status >= 500:
		return protocol.Errorf(protocol.Unavailable, "Google Cloud had a problem.")
	}
	return protocol.Errorf(protocol.InvalidRequest, "Google Cloud did not accept the request. It said: %s", message)
}

func denied(message string) *protocol.Error {
	m := aboutPermission.FindStringSubmatch(message)
	if m == nil {
		return protocol.Errorf(protocol.PermissionDenied, "This service account may not do that. It said: %s", message)
	}
	e := protocol.Errorf(protocol.PermissionDenied, "This service account may not do that. It needs the permission %s.", m[1])
	e.Permission = m[1]
	return e
}

// code is what Google itself called a failure.
func code(err error) string {
	var e *protocol.Error
	if errors.As(err, &e) && e.Provider != nil {
		return e.Provider.Code
	}
	return ""
}

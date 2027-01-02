// Package oracle is the Oracle Cloud module: Compute, Networking and Block
// Volume for what Flui makes, DNS for domains, the public price list for what
// it costs.
package oracle

import (
	"cmp"
	"context"
	"crypto/md5" //nolint:gosec // it is how Oracle names a key, not a protection
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/core"
	"github.com/oracle/oci-go-sdk/v65/dns"
	"github.com/oracle/oci-go-sdk/v65/identity"

	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const apiVersion = "20160918"

// account is one tenancy of Oracle Cloud, seen by one of its users.
type account struct {
	provider    common.ConfigurationProvider
	tenancy     string
	compartment string
	// home is the region written in the configuration.
	home     string
	endpoint string
	who      string
}

// signature is a key already read: reading it takes longer than using it.
type signature struct {
	common.ConfigurationProvider
	key *rsa.PrivateKey
}

func (s signature) PrivateRSAKey() (*rsa.PrivateKey, error) { return s.key, nil }

var (
	signatures module.Remembered[signature]
	anOCID     = regexp.MustCompile(`^ocid1\.[a-z0-9]+\.[a-z0-9-]*\.[a-z0-9-]*\.[a-z0-9._-]+$`)
	aRegion    = regexp.MustCompile(`^[a-z]{2,3}(-[a-z]+)+-\d+$`)
)

// written reads the configuration the console shows when a key is added.
func written(text string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(text) {
		k, v, found := strings.Cut(line, "=")
		if found && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			v, _, _ = strings.Cut(v, "#")
			out[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	return out
}

func open(c *protocol.Connection) (account, error) {
	var a account
	if c == nil || strings.TrimSpace(c.Settings["configuration"]) == "" {
		return a, protocol.Invalid("configuration", "The configuration Oracle Cloud shows when a key is added is missing.")
	}
	file := written(c.Settings["configuration"])
	a.tenancy, a.home = file["tenancy"], strings.ToLower(file["region"])
	for _, one := range []string{"tenancy", "user"} {
		if !anOCID.MatchString(file[one]) || !strings.HasPrefix(file[one], "ocid1."+one+".") {
			return a, protocol.Invalid("configuration", "The configuration has no line %q with an identifier of Oracle Cloud. Paste the whole text the console shows.", one+"=")
		}
	}
	if !aRegion.MatchString(a.home) {
		return a, protocol.Invalid("configuration", "The configuration has no line \"region=\" with a region like eu-frankfurt-1.")
	}
	a.compartment = cmp.Or(strings.TrimSpace(c.Settings["compartment"]), a.tenancy)
	if !anOCID.MatchString(a.compartment) {
		return a, protocol.Invalid("compartment", "This is not the identifier of a compartment. It starts with ocid1.compartment.")
	}
	a.endpoint = strings.TrimRight(c.Settings["address"], "/")
	if a.endpoint != "" && !rest.Private(a.endpoint) {
		return a, protocol.Invalid("address", "The address of Oracle Cloud has to start with https.")
	}
	key := strings.TrimSpace(c.Secrets["privateKey"])
	if key == "" {
		return a, protocol.Errorf(protocol.InvalidCredentials, "Oracle Cloud needs the private key.")
	}
	a.who = hash(strings.Join([]string{a.endpoint, a.tenancy, file["user"], a.compartment, a.home, key}, "\n"), 32)
	s, err := signatures.Get(a.who, 24*time.Hour, func() (signature, error) { return signer(a.tenancy, file["user"], a.home, file["fingerprint"], key) })
	a.provider = s
	return a, err
}

func signer(tenancy, user, region, print, text string) (signature, error) {
	key, err := common.PrivateKeyFromBytes([]byte(text), nil)
	if err != nil || key == nil {
		return signature{}, protocol.Errorf(protocol.InvalidCredentials, "The private key could not be read. Paste the whole .pem file, made without a password.")
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return signature{}, err
	}
	sum := md5.Sum(public) //nolint:gosec // see above
	parts := []string{}
	for _, b := range sum {
		parts = append(parts, hex.EncodeToString([]byte{b}))
	}
	mine := strings.Join(parts, ":")
	if print != "" && !strings.EqualFold(print, mine) {
		return signature{}, protocol.Errorf(protocol.InvalidCredentials, "The private key is not the one of this configuration. Paste the configuration and the key that were made together.")
	}
	return signature{common.NewRawConfigurationProvider(tenancy, user, region, mine, text, nil), key}, nil
}

// region is Oracle Cloud in one place. Each place answers for itself only.
type region struct {
	name        string
	compartment string
	compute     core.ComputeClient
	network     core.VirtualNetworkClient
	storage     core.BlockstorageClient
	identity    identity.IdentityClient
	domains     dns.DnsClient
}

func (a account) in(name string) (region, error) {
	r := region{name: name, compartment: a.compartment}
	signer := common.DefaultRequestSigner(a.provider)
	base := common.DefaultBaseClientWithSigner(signer)
	base.HTTPClient, base.UserAgent = rest.Web, "flui-provider-oracle/"+version
	// The library can be told by the environment to ask again on its own, or
	// to stop asking after a few failures.
	never := common.NoRetryPolicy()
	base.Configuration.RetryPolicy, base.Configuration.CircuitBreaker = &never, nil
	r.compute, r.network = core.ComputeClient{BaseClient: base}, core.VirtualNetworkClient{BaseClient: base}
	r.storage, r.identity = core.BlockstorageClient{BaseClient: base}, identity.IdentityClient{BaseClient: base}
	r.domains = dns.DnsClient{BaseClient: base}
	r.domains.SetRegion(name)
	r.compute.SetRegion(name)
	r.network.SetRegion(name)
	r.storage.SetRegion(name)
	r.identity.SetRegion(name)
	for _, one := range []*common.BaseClient{&r.compute.BaseClient, &r.network.BaseClient, &r.storage.BaseClient, &r.identity.BaseClient, &r.domains.BaseClient} {
		one.BasePath = apiVersion
		if one == &r.domains.BaseClient {
			one.BasePath = dnsVersion
		}
		if a.endpoint != "" {
			one.Host, one.BasePath = a.endpoint, name+"/"+one.BasePath
		}
		if !strings.HasPrefix(one.Host, "https://") && a.endpoint == "" {
			return r, protocol.Invalid("location", "Oracle Cloud has no region %s.", name)
		}
	}
	return r, nil
}

func hash(text string, n int) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:n]
}

const (
	wrongState = "IncorrectState"
	// hiddenOrGone is one answer for two things: it is not there, or this user
	// may not see it.
	hiddenOrGone    = "NotAuthorizedOrNotFound"
	relatedIsHidden = "RelatedResourceNotAuthorizedOrNotFound"
)

var anyOCID = regexp.MustCompile(`ocid1\.[A-Za-z0-9._-]+`)

func code(err error) string {
	var e *protocol.Error
	if errors.As(err, &e) && e.Provider != nil {
		return e.Provider.Code
	}
	return ""
}

func said(err error) error {
	var known *protocol.Error
	var u *url.Error
	switch {
	case err == nil, errors.As(err, &known), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.As(err, &u):
		return rest.Unreached(err)
	}
	s, ok := common.IsServiceError(err)
	if !ok {
		return protocol.Errorf(protocol.Unavailable, "Oracle Cloud answered something that could not be read.")
	}
	message := rest.Short(anyOCID.ReplaceAllString(s.GetMessage(), "…"))
	return meaning(s.GetHTTPStatusCode(), s.GetCode(), message).From(s.GetCode(), message)
}

func meaning(status int, reason, message string) *protocol.Error {
	if full := strings.ToLower(message); strings.Contains(full, "out of host capacity") || strings.Contains(full, "out of capacity") {
		return protocol.Errorf(protocol.Capacity, "Oracle Cloud has no room for this machine right now. It happens often with the free ones: try later, or choose another size.")
	}
	switch reason {
	case "LimitExceeded", "QuotaExceeded":
		e := protocol.Errorf(protocol.Quota, "This account of Oracle Cloud has reached a limit. It said: %s", message)
		e.Limit = message
		return e
	case hiddenOrGone, relatedIsHidden:
		return protocol.Errorf(protocol.NotFound, "There is nothing like that at Oracle Cloud, or this user may not see it.")
	case wrongState:
		e := protocol.Errorf(protocol.Conflict, "Oracle Cloud cannot do that while something else is going on.")
		e.Retryable = true
		return e
	}
	switch {
	case status == http.StatusUnauthorized:
		return protocol.Errorf(protocol.InvalidCredentials, "Oracle Cloud refused the key. It may have been deleted, or added a moment ago: a new one takes a few minutes. The clock of this computer has to be right too.")
	case status == http.StatusForbidden:
		return protocol.Errorf(protocol.PermissionDenied, noPolicy)
	case status == http.StatusNotFound:
		return protocol.Errorf(protocol.NotFound, "There is nothing like that at Oracle Cloud.")
	case status == http.StatusTooManyRequests:
		return protocol.Errorf(protocol.RateLimited, "Oracle Cloud asked to slow down.")
	case status == http.StatusConflict, status == http.StatusPreconditionFailed:
		return protocol.Errorf(protocol.Conflict, "Oracle Cloud cannot do that the way things are now. It said: %s", message)
	case status >= 500:
		return protocol.Errorf(protocol.Unavailable, "Oracle Cloud had a problem.")
	}
	return protocol.Errorf(protocol.InvalidRequest, "Oracle Cloud did not accept the request. It said: %s", message)
}

const noPolicy = "This user of Oracle Cloud may not do that. Its group needs a policy that lets it manage all resources of the compartment."

const noRegions = "This user of Oracle Cloud may not see which regions the account has. Its group needs a policy that lets it inspect tenancies."

func missing(what string) error {
	return protocol.Errorf(protocol.NotFound, "There is no %s with that id at Oracle Cloud.", what)
}

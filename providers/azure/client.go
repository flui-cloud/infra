// Package azure is the Microsoft Azure module: Resource Manager for what Flui
// makes, all of it in one resource group, and the public list of retail prices
// for what it costs.
package azure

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

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/dns/armdns"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v13"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armresources/v3"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armsubscriptions/v2"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const (
	manager      = "https://management.azure.com"
	signIn       = "https://login.microsoftonline.com"
	defaultGroup = "flui"
)

// account is one resource group of one subscription.
type account struct {
	subscription, group string
	// prices is where the price list is, and who names this connection.
	prices, who string

	vms       *armcompute.VirtualMachinesClient
	disks     *armcompute.DisksClient
	skus      *armcompute.ResourceSKUsClient
	usage     *armcompute.UsageClient
	cards     *armnetwork.InterfacesClient
	addresses *armnetwork.PublicIPAddressesClient
	walls     *armnetwork.SecurityGroupsClient
	networks  *armnetwork.VirtualNetworksClient
	subnets   *armnetwork.SubnetsClient
	groups    *armresources.ResourceGroupsClient
	services  *armresources.ProvidersClient
	about     *armsubscriptions.Client
	domains   *armdns.ZonesClient
	records   *armdns.RecordSetsClient
}

var (
	accounts module.Remembered[account]
	aGUID    = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	aGroup   = regexp.MustCompile(`^[\p{L}\p{N}_().-]{0,89}[\p{L}\p{N}_()-]$`)
)

func open(c *protocol.Connection) (account, error) {
	var none account
	if c == nil {
		c = &protocol.Connection{}
	}
	said := map[string]string{}
	for key, name := range map[string]string{"tenant": "Directory (tenant) ID", "client": "Application (client) ID", "subscription": "Subscription ID"} {
		said[key] = strings.ToLower(strings.TrimSpace(c.Settings[key]))
		if !aGUID.MatchString(said[key]) {
			return none, protocol.Invalid(key, "The %s is a code like 1b4e28ba-2fa1-11d2-883f-0016d3cca427.", name)
		}
	}
	group := cmp.Or(strings.TrimSpace(c.Settings["resourceGroup"]), defaultGroup)
	if !aGroup.MatchString(group) {
		return none, protocol.Invalid("resourceGroup", "%q cannot be the name of a resource group.", group)
	}
	endpoint := strings.TrimRight(c.Settings["address"], "/")
	if endpoint != "" && !rest.Private(endpoint) {
		return none, protocol.Invalid("address", "The address of Azure has to start with https.")
	}
	secret := strings.TrimSpace(c.Secrets["clientSecret"])
	if secret == "" {
		return none, protocol.Errorf(protocol.InvalidCredentials, "Azure needs the client secret.")
	}
	if aGUID.MatchString(strings.ToLower(secret)) {
		return none, protocol.Errorf(protocol.InvalidCredentials, "This is the ID of the client secret, not its value. The value is shown only once, when the secret is created.")
	}
	who := hash(strings.Join([]string{endpoint, said["tenant"], said["client"], said["subscription"], group, secret}, "\n"), 32)
	return accounts.Get(who, 24*time.Hour, func() (account, error) {
		a := account{subscription: said["subscription"], group: group, who: who, prices: cmp.Or(endpoint, "https://prices.azure.com")}
		asks := clientcredentials.Config{ClientID: said["client"], ClientSecret: secret, AuthStyle: oauth2.AuthStyleInParams,
			TokenURL: cmp.Or(endpoint, signIn) + "/" + said["tenant"] + "/oauth2/v2.0/token", Scopes: []string{manager + "/.default"}}
		return a.connect(proof{asks.TokenSource(context.WithValue(context.Background(), oauth2.HTTPClient, rest.Web))}, endpoint)
	})
}

// proof gives Azure's library a token of the standard library for tokens: its
// own one weighs more than all the rest.
type proof struct{ oauth2.TokenSource }

func (p proof) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	t, err := p.Token()
	if err != nil {
		return azcore.AccessToken{}, err
	}
	return azcore.AccessToken{Token: t.AccessToken, ExpiresOn: t.Expiry}, nil
}

func (a account) connect(by azcore.TokenCredential, endpoint string) (account, error) {
	o := &arm.ClientOptions{ClientOptions: policy.ClientOptions{
		Transport: rest.Web,
		// The library would ask again on its own.
		Retry:     policy.RetryOptions{MaxRetries: -1},
		Telemetry: policy.TelemetryOptions{ApplicationID: "flui/" + version},
		Cloud:     cloud.AzurePublic,
	}, DisableRPRegistration: true}
	if endpoint != "" {
		o.Cloud = cloud.Configuration{Services: map[cloud.ServiceName]cloud.ServiceConfiguration{cloud.ResourceManager: {Endpoint: endpoint, Audience: manager}}}
		o.InsecureAllowCredentialWithHTTP = true
	}
	var all [14]error
	a.vms, all[0] = armcompute.NewVirtualMachinesClient(a.subscription, by, o)
	a.disks, all[1] = armcompute.NewDisksClient(a.subscription, by, o)
	a.skus, all[2] = armcompute.NewResourceSKUsClient(a.subscription, by, o)
	a.cards, all[3] = armnetwork.NewInterfacesClient(a.subscription, by, o)
	a.addresses, all[4] = armnetwork.NewPublicIPAddressesClient(a.subscription, by, o)
	a.walls, all[5] = armnetwork.NewSecurityGroupsClient(a.subscription, by, o)
	a.networks, all[6] = armnetwork.NewVirtualNetworksClient(a.subscription, by, o)
	a.subnets, all[7] = armnetwork.NewSubnetsClient(a.subscription, by, o)
	a.groups, all[8] = armresources.NewResourceGroupsClient(a.subscription, by, o)
	a.services, all[9] = armresources.NewProvidersClient(a.subscription, by, o)
	a.about, all[10] = armsubscriptions.NewClient(by, o)
	a.usage, all[11] = armcompute.NewUsageClient(a.subscription, by, o)
	a.domains, all[12] = armdns.NewZonesClient(a.subscription, by, o)
	a.records, all[13] = armdns.NewRecordSetsClient(a.subscription, by, o)
	return a, errors.Join(all[:]...)
}

func hash(text string, n int) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:n]
}

func code(err error) string {
	var e *protocol.Error
	if errors.As(err, &e) && e.Provider != nil {
		return e.Provider.Code
	}
	return ""
}

var (
	aPath   = regexp.MustCompile(`(?i)/subscriptions/[^\s'"]*/([^/\s'"]+)`)
	anyGUID = regexp.MustCompile(`(?i)[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`)
)

// plain is what Azure said, without what names the account.
func plain(message string) string {
	return rest.Short(anyGUID.ReplaceAllString(aPath.ReplaceAllString(strings.Join(strings.Fields(message), " "), "$1"), "…"))
}

func said(err error) error {
	var known *protocol.Error
	var u *url.Error
	var refused *oauth2.RetrieveError
	var e *azcore.ResponseError
	switch {
	case err == nil, errors.As(err, &known), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.As(err, &refused):
		return unsigned(refused)
	case errors.As(err, &e):
		if e.StatusCode < http.StatusBadRequest {
			// It was accepted in a way the library does not know.
			return protocol.Errorf(protocol.Unavailable, "Azure answered something that could not be read.")
		}
		message := plain(messageOf(e))
		out := meaning(e.StatusCode, e.ErrorCode, message).From(e.ErrorCode, message)
		if out.Code == protocol.RateLimited && e.RawResponse != nil {
			_ = out.After(max(rest.Wait(e.RawResponse.Header), time.Second))
		}
		return out
	case errors.As(err, &u):
		return rest.Unreached(err)
	}
	return protocol.Errorf(protocol.Unavailable, "Azure answered something that could not be read.")
}

func messageOf(e *azcore.ResponseError) string {
	if e.RawResponse == nil {
		return ""
	}
	raw, err := runtime.Payload(e.RawResponse)
	var body struct {
		Error struct{ Message string }
		// Message is where the DNS of Azure says it.
		Message string
	}
	if err != nil || json.Unmarshal(raw, &body) != nil {
		return ""
	}
	return cmp.Or(body.Error.Message, body.Message)
}

// unsigned is why Azure gave no token.
func unsigned(e *oauth2.RetrieveError) error {
	status := 0
	if e.Response != nil {
		status = e.Response.StatusCode
	}
	switch {
	case status == http.StatusTooManyRequests:
		return protocol.Errorf(protocol.RateLimited, "Azure asked to slow down.")
	case status >= 500 || status < 400:
		return protocol.Errorf(protocol.Unavailable, "Azure had a problem while checking the credentials.")
	}
	first, _, _ := strings.Cut(e.ErrorDescription, ":")
	out := protocol.Errorf(protocol.InvalidCredentials, "Azure refused the credentials.")
	switch first {
	case "AADSTS7000215":
		out.Message = "Azure refused the client secret. It is its value, not its ID, and it goes with this application only."
	case "AADSTS7000222":
		out.Message = "The client secret has expired. Create another one in Azure."
	case "AADSTS700016":
		out.Message = "This directory of Azure has no application with that client ID."
	case "AADSTS90002", "AADSTS900023":
		out.Message = "Azure knows no directory with that tenant ID."
	}
	return out.From(first, "")
}

const (
	noGroup = "ResourceGroupNotFound"
	notOn   = "MissingSubscriptionRegistration"
	noRight = "This application may not do that in Azure. Give it the role Contributor in the subscription, or Reader there and Contributor in the resource group."
)

// Azure has many ways to say the same thing.
var (
	full = []string{"SkuNotAvailable", "AllocationFailed", "ZonalAllocationFailed", "OverconstrainedAllocationRequest", "OverconstrainedZonalAllocationRequest"}
	busy = []string{"AnotherOperationInProgress", "ReferencedResourceNotProvisioned", "RetryableError", "NicReservedForAnotherVm", "CanceledAndSupersededDueToAnotherOperation",
		notOn, "ResourceGroupBeingDeleted", "AttachDiskWhileBeingDetached", "PreconditionFailed"}
)

func meaning(status int, reason, message string) *protocol.Error {
	limited := strings.HasSuffix(reason, "LimitReached") || strings.HasPrefix(reason, "QuotaExceeded") || reason == "OperationNotAllowed" && strings.Contains(strings.ToLower(message), "quota")
	switch {
	case has(full, reason):
		return protocol.Errorf(protocol.Capacity, "Azure has no room for this machine there right now, or does not give it to this subscription. Try another size or another region.")
	case limited:
		e := protocol.Errorf(protocol.Quota, "This subscription of Azure has reached a limit. It said: %s", message)
		e.Limit = message
		return e
	case has(busy, reason):
		return protocol.Errorf(protocol.Conflict, "Azure is still doing something else with this.")
	case reason == "RequestDisallowedByPolicy":
		return protocol.Errorf(protocol.PermissionDenied, "A policy of this subscription of Azure does not allow it. It said: %s", message)
	case reason == "SubscriptionNotFound":
		return protocol.Errorf(protocol.PermissionDenied, "Azure knows no such subscription, or this application has no role in it.")
	case status == http.StatusUnauthorized:
		return protocol.Errorf(protocol.InvalidCredentials, "Azure did not accept the credentials for this subscription. It has to be in the same directory as the application.")
	case status == http.StatusForbidden:
		return protocol.Errorf(protocol.PermissionDenied, noRight)
	case status == http.StatusNotFound:
		return protocol.Errorf(protocol.NotFound, "There is nothing like that in Azure.")
	case status == http.StatusTooManyRequests:
		return protocol.Errorf(protocol.RateLimited, "Azure asked to slow down.")
	case status == http.StatusConflict, status == http.StatusPreconditionFailed:
		return protocol.Errorf(protocol.Conflict, "Azure cannot do that the way things are now. It said: %s", message)
	case status >= 500:
		return protocol.Errorf(protocol.Unavailable, "Azure had a problem.")
	}
	return protocol.Errorf(protocol.InvalidRequest, "Azure did not accept the request. It said: %s", message)
}

func has(all []string, one string) bool {
	for _, x := range all {
		if strings.EqualFold(x, one) {
			return true
		}
	}
	return false
}

func missing(what string) error {
	return protocol.Errorf(protocol.NotFound, "There is no %s with that id in Azure.", what)
}

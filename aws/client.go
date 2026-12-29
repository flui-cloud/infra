// Package aws puts the official library of Amazon Web Services in the shape
// the module works with: small types, whole lists and the errors of Flui.
package aws

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/freetier"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/pricing"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

// Key is an access key.
type Key struct{ ID, Secret string }

// Client calls the services of one account.
type Client struct {
	Key Key
	// Address replaces every endpoint in tests.
	Address string
}

// global is the region the services without one are called in.
const global = "us-east-1"

// config never lets the library repeat a call: whether to send one again is
// decided by who knows what the first one may have made.
func (c Client) config(region string) sdk.Config {
	out := sdk.Config{Region: region, Credentials: credentials.NewStaticCredentialsProvider(c.Key.ID, c.Key.Secret, ""),
		HTTPClient: rest.Web, Retryer: func() sdk.Retryer { return sdk.NopRetryer{} }}
	if c.Address != "" {
		out.BaseEndpoint = &c.Address
	}
	return out
}

func (c Client) IAM() *iam.Client           { return iam.NewFromConfig(c.config(global)) }
func (c Client) Pricing() *pricing.Client   { return pricing.NewFromConfig(c.config(global)) }
func (c Client) FreeTier() *freetier.Client { return freetier.NewFromConfig(c.config(global)) }

// EC2 is EC2 in one region.
func (c Client) EC2(region string) EC2Region {
	return EC2Region{API: ec2.NewFromConfig(c.config(region)), Name: region}
}

// Identity is the account behind the key.
func (c Client) Identity(ctx context.Context) (account string, err error) {
	out, err := Ask(ctx, sts.NewFromConfig(c.config(global)).GetCallerIdentity, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", err
	}
	return sdk.ToString(out.Account), nil
}

// Ask makes one call of the library and puts its failure in the terms of Flui.
func Ask[I, O, Options any](ctx context.Context, call func(context.Context, *I, ...func(*Options)) (*O, error), in *I) (*O, error) {
	out, err := call(ctx, in)
	if err != nil {
		return nil, refusal(ctx, err)
	}
	return out, nil
}

// Tell is Ask for a call whose answer says nothing.
func Tell[I, O, Options any](ctx context.Context, call func(context.Context, *I, ...func(*Options)) (*O, error), in *I) error {
	_, err := Ask(ctx, call, in)
	return err
}

func has(code string, parts ...string) bool {
	for _, p := range parts {
		if strings.Contains(code, p) {
			return true
		}
	}
	return false
}

var (
	missing     = regexp.MustCompile(`not authorized to perform: ([a-z0-9-]+:\w+)`)
	malformedID = regexp.MustCompile(`^Invalid\w*I[dD]\.Malformed$`)
)

// permission is the name a person looks for in IAM.
func permission(err error) string {
	var o *smithy.OperationError
	if !errors.As(err, &o) {
		return ""
	}
	return strings.ToLower(strings.ReplaceAll(o.ServiceID, " ", "")) + ":" + o.OperationName
}

func refusal(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	status := 0
	var answered *smithyhttp.ResponseError
	if errors.As(err, &answered) {
		status = answered.HTTPStatusCode()
	}
	var said smithy.APIError
	if !errors.As(err, &said) {
		var sent *url.Error
		var ours *smithy.SerializationError
		switch {
		case status >= 500:
			return protocol.Errorf(protocol.Unavailable, "AWS had a problem.").From(strconv.Itoa(status), "")
		case errors.As(err, &sent):
			return rest.Unreached(err)
		case errors.As(err, &ours):
			return protocol.Errorf(protocol.InvalidRequest, "The request to AWS is not complete.").From("", err.Error())
		}
		return protocol.Errorf(protocol.Unavailable, "The answer of AWS could not be read.")
	}
	return refused(status, said.ErrorCode(), said.ErrorMessage(), permission(err))
}

func refused(status int, code, message, permission string) error {
	var e *protocol.Error
	switch {
	case has(code, "AuthFailure", "InvalidClientTokenId", "SignatureDoesNotMatch", "UnrecognizedClient", "InvalidAccessKeyId", "ExpiredToken", "IncompleteSignature"):
		e = protocol.Errorf(protocol.InvalidCredentials, "AWS refused the access key.")
	case has(code, "OptInRequired", "PendingVerification", "Blocked", "AccountProblem"):
		e = protocol.Errorf(protocol.AccessBlocked, "AWS does not let this account do that yet. Open the AWS console to see what is missing.")
	case has(code, "UnauthorizedOperation", "AccessDenied"):
		// One call can need more than its own: making something with tags also
		// needs the permission to write tags.
		if m := missing.FindStringSubmatch(message); m != nil {
			permission = m[1]
		}
		e = protocol.Errorf(protocol.PermissionDenied, "This access key may not do that. It needs the permission %s.", permission)
		e.Permission = permission
		// The message names the account and the user.
		message = ""
	case has(code, "LimitExceeded", "QuotaExceeded") && !has(code, "RequestLimitExceeded"):
		e = protocol.Errorf(protocol.Quota, "This AWS account has reached a limit.")
		e.Limit = rest.Short(message)
	case has(code, "InsufficientInstanceCapacity", "InsufficientCapacity") || code == "Unsupported":
		e = protocol.Errorf(protocol.Capacity, "AWS has no room for this machine here right now.")
	case has(code, "Throttl", "RequestLimitExceeded", "TooManyRequests"):
		e = protocol.Errorf(protocol.RateLimited, "AWS asked to slow down.")
	case has(code, ".NotFound", "NoSuchEntity", "NotFoundException") || malformedID.MatchString(code):
		e = protocol.Errorf(protocol.NotFound, "There is nothing with that id at AWS.")
	case has(code, "DependencyViolation", "IncorrectState", "IncorrectInstanceState", "InUse", "ResourceInUse"):
		e = protocol.Errorf(protocol.Conflict, "AWS cannot do that while something else is going on.")
		e.Retryable = true
	case has(code, "Duplicate", "AlreadyExists", "IdempotentParameterMismatch"):
		e = protocol.Errorf(protocol.Conflict, "That is already there at AWS.")
	case status >= 500:
		e = protocol.Errorf(protocol.Unavailable, "AWS had a problem.")
	default:
		e = protocol.Errorf(protocol.InvalidRequest, "AWS did not accept the request.")
		if message != "" {
			e.Message += " It said: " + rest.Short(message)
		}
	}
	if code == "" || code == "UnknownError" {
		code = strconv.Itoa(status)
	}
	return e.From(code, message)
}

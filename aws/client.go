package aws

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const maxAnswer = 64 << 20

// Client calls the services of one account.
type Client struct {
	Key Key
	// Address replaces every endpoint in tests. The service and the region
	// are still in the signature.
	Address string
}

// Service is where a call goes. Global services are signed for one region.
// Version is the one of its API, or of JSON for the services that speak it.
type Service struct{ Name, Region, Version string }

func EC2(region string) Service { return Service{"ec2", region, "2016-11-15"} }

// global is the region calls to the services without one are signed for.
const global = "us-east-1"

var (
	STS     = Service{"sts", global, "2011-06-15"}
	IAM     = Service{"iam", global, "2010-05-08"}
	Pricing = Service{"pricing", global, "1.1"}
	// FreeTier only answers here, for every region.
	FreeTier = Service{"freetier", global, "1.0"}
)

func (c Client) endpoint(s Service) string {
	switch {
	case c.Address != "":
		return c.Address + "/"
	case s.Name == "iam":
		return "https://iam.amazonaws.com/"
	case s.Name == "freetier":
		return "https://freetier." + s.Region + ".api.aws/"
	case s.Name == "pricing":
		return "https://api.pricing." + s.Region + ".amazonaws.com/"
	}
	host := "https://" + s.Name + "." + s.Region + ".amazonaws.com"
	if strings.HasPrefix(s.Region, "cn-") {
		host += ".cn"
	}
	return host + "/"
}

// Query calls EC2, STS or IAM and reads their XML.
func (c Client) Query(ctx context.Context, s Service, action string, params url.Values, out any) error {
	form := url.Values{"Action": {action}, "Version": {s.Version}}
	for k, v := range params {
		form[k] = v
	}
	raw, err := c.send(ctx, s, map[string]string{"Content-Type": "application/x-www-form-urlencoded; charset=utf-8"}, []byte(form.Encode()), action)
	if err != nil || out == nil {
		return err
	}
	if xml.Unmarshal(raw, out) != nil {
		return protocol.Errorf(protocol.Unavailable, "The answer of AWS could not be read.")
	}
	return nil
}

// JSON calls the services that speak it.
func (c Client) JSON(ctx context.Context, s Service, target string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	raw, err := c.send(ctx, s, map[string]string{"Content-Type": "application/x-amz-json-" + s.Version, "X-Amz-Target": target}, b, target)
	if err != nil {
		return err
	}
	if json.Unmarshal(raw, out) != nil {
		return protocol.Errorf(protocol.Unavailable, "The answer of AWS could not be read.")
	}
	return nil
}

var web = &http.Client{
	Timeout:       55 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (c Client) send(ctx context.Context, s Service, head map[string]string, body []byte, action string) ([]byte, error) {
	u, err := url.Parse(c.endpoint(s))
	if err != nil {
		return nil, protocol.Invalid("region", "%q is not a region of AWS.", s.Region)
	}
	c.Key.Sign(http.MethodPost, u, head, body, s.Name, s.Region, time.Now())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range head {
		req.Header.Set(k, v)
	}
	res, err := web.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, protocol.Errorf(protocol.Unavailable, "AWS could not be reached.")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return nil, protocol.Errorf(protocol.Unavailable, "The answer of AWS was cut short.")
	}
	if res.StatusCode >= 300 {
		return nil, refusal(res.StatusCode, raw, permission(s, action))
	}
	return raw, nil
}

// permission is the name a person looks for in IAM.
func permission(s Service, action string) string {
	if at := strings.LastIndex(action, "."); at >= 0 {
		action = action[at+1:]
	}
	return s.Name + ":" + action
}

// said reads an error in the three shapes AWS has.
func said(raw []byte) (code, message string) {
	var x struct {
		Code    string `xml:"Errors>Error>Code"`
		Message string `xml:"Errors>Error>Message"`
		Other   struct {
			Code    string `xml:"Code"`
			Message string `xml:"Message"`
		} `xml:"Error"`
	}
	if xml.Unmarshal(raw, &x) == nil && x.Code+x.Other.Code != "" {
		return x.Code + x.Other.Code, x.Message + x.Other.Message
	}
	var j struct {
		Type string `json:"__type"`
		Low  string `json:"message"`
	}
	if json.Unmarshal(raw, &j) == nil {
		return j.Type[strings.LastIndex(j.Type, "#")+1:], j.Low
	}
	return "", ""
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

func refusal(status int, raw []byte, permission string) error {
	code, message := said(raw)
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
	if code == "" {
		code = strconv.Itoa(status)
	}
	return e.From(code, message)
}

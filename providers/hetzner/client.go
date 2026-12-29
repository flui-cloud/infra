package hetzner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const (
	defaultAddress = "https://api.hetzner.cloud/v1"
	pageSize       = 50
	maxPages       = 200
)

type client struct{ address, token string }

func open(c *protocol.Connection) (client, error) {
	token := strings.TrimSpace(c.Secrets["token"])
	if token == "" {
		return client{}, protocol.Errorf(protocol.InvalidCredentials, "Hetzner needs an API token.")
	}
	address := strings.TrimRight(c.Settings["address"], "/")
	if address == "" {
		address = defaultAddress
	}
	if !rest.Private(address) {
		return client{}, protocol.Invalid("address", "The address of Hetzner has to start with https.")
	}
	return client{address, token}, nil
}

func (c client) get(ctx context.Context, path string, query url.Values, out any) error {
	address := c.address + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	_, err := rest.Send(ctx, rest.Request{Method: http.MethodGet, URL: address,
		Head: map[string]string{"Authorization": "Bearer " + c.token}, Out: out, Refused: refusal})
	return err
}

// one reads a single thing by its number.
func one[T any](ctx context.Context, c client, path, name string, ref contract.Ref) (T, error) {
	var out T
	if _, err := strconv.ParseInt(ref.ID, 10, 64); err != nil {
		return out, protocol.Errorf(protocol.NotFound, "There is nothing with that id at Hetzner.")
	}
	var page map[string]json.RawMessage
	if err := c.get(ctx, path+"/"+ref.ID, nil, &page); err != nil {
		return out, err
	}
	if json.Unmarshal(page[name], &out) != nil {
		return out, protocol.Errorf(protocol.Unavailable, "Hetzner's answer could not be read.")
	}
	return out, nil
}

// all follows a list to its end.
func all[T any](ctx context.Context, c client, path, name string, query url.Values) ([]T, error) {
	out, q := []T{}, url.Values{}
	for k, v := range query {
		q[k] = v
	}
	q.Set("per_page", strconv.Itoa(pageSize))
	page := 1
	for range maxPages {
		q.Set("page", strconv.Itoa(page))
		var answer map[string]json.RawMessage
		if err := c.get(ctx, path, q, &answer); err != nil {
			return nil, err
		}
		var items []T
		var meta struct {
			Pagination *struct {
				Next int `json:"next_page"`
			} `json:"pagination"`
		}
		if json.Unmarshal(answer[name], &items) != nil || answer["meta"] != nil && json.Unmarshal(answer["meta"], &meta) != nil {
			return nil, protocol.Errorf(protocol.Unavailable, "Hetzner's list could not be read.")
		}
		out = append(out, items...)
		if meta.Pagination == nil || meta.Pagination.Next <= page {
			return out, nil
		}
		page = meta.Pagination.Next
	}
	return nil, protocol.Errorf(protocol.Unavailable, "Hetzner's list never ended.")
}

func selector(labels contract.Labels) url.Values {
	if len(labels) == 0 {
		return nil
	}
	parts := []string{}
	for k, v := range labels {
		parts = append(parts, k+"=="+v)
	}
	slices.Sort(parts)
	return url.Values{"label_selector": {strings.Join(parts, ",")}}
}

func refusal(res *http.Response, raw []byte) error {
	var said struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &said)
	code, message := said.Error.Code, rest.Short(said.Error.Message)
	var e *protocol.Error
	switch status := res.StatusCode; {
	case status == 401:
		e = protocol.Errorf(protocol.InvalidCredentials, "Hetzner refused the API token.")
	case code == "resource_limit_exceeded":
		e = protocol.Errorf(protocol.Quota, "This Hetzner project has reached a limit.")
		e.Limit = message
	case code == "resource_unavailable" || code == "placement_error":
		e = protocol.Errorf(protocol.Capacity, "Hetzner has no room for this right now.")
	case status == 403:
		e = protocol.Errorf(protocol.PermissionDenied, "This API token may not do that. A token that can read and write is needed.")
	case status == 404:
		e = protocol.Errorf(protocol.NotFound, "There is nothing with that id at Hetzner.")
	case status == 429:
		e = protocol.Errorf(protocol.RateLimited, "Hetzner asked to slow down.")
		if d := wait(res.Header); d > 0 {
			e = e.After(d)
		}
	case status == 409 || status == 423:
		e = protocol.Errorf(protocol.Conflict, "Hetzner cannot do that while something else is going on.")
		e.Retryable = code != "uniqueness_error"
	case status == 400 || status == 422:
		e = protocol.Errorf(protocol.InvalidRequest, "Hetzner did not accept the request.")
	default:
		e = protocol.Errorf(protocol.Unavailable, "Hetzner had a problem.")
	}
	if code == "" {
		code = strconv.Itoa(res.StatusCode)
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

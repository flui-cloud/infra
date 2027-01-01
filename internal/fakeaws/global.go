package fakeaws

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// global are the calls of STS.
func (c *Cloud) global(action string, _ url.Values) (string, *refusal) {
	if action != "GetCallerIdentity" {
		return "", refuse("InvalidAction", action)
	}
	return el("Account", Account), nil
}

const priced = `{"product":{"attributes":{"instanceType":%q}},"terms":{"OnDemand":{"a":{"priceDimensions":{"b":{"unit":%q,"pricePerUnit":{"USD":%q}}}}}}}`

const address = `{"product":{"attributes":{"usagetype":"EUS1-PublicIPv4:%s"}},"terms":{"OnDemand":{"a":{"priceDimensions":{"b":{"unit":"Hrs","pricePerUnit":{"USD":%q}}}}}}}`

func (c *Cloud) json(w http.ResponseWriter, r *http.Request, body []byte) {
	_, action, _ := strings.Cut(r.Header.Get("X-Amz-Target"), ".")
	c.mu.Lock()
	denied := slices.Contains(c.faults.Denied, action)
	c.mu.Unlock()
	if denied {
		w.WriteHeader(400)
		fmt.Fprint(w, `{"__type":"com.amazon#AccessDeniedException","message":"User is not authorized."}`)
		return
	}
	version := "1.1"
	if action == "GetAccountPlanState" {
		version = "1.0"
	}
	if r.Header.Get("Content-Type") != "application/x-amz-json-"+version {
		w.WriteHeader(404)
		fmt.Fprint(w, `{"__type":"UnknownOperationException"}`)
		return
	}
	if action == "GetAccountPlanState" {
		fmt.Fprint(w, `{"accountPlanType":"FREE","accountPlanStatus":"ACTIVE","accountPlanExpirationDate":"2027-06-01T00:00:00Z","accountPlanRemainingCredits":{"amount":87.5,"unit":"USD"}}`)
		return
	}
	var ask struct{ NextToken string }
	_ = json.Unmarshal(body, &ask)
	list, next := []string{fmt.Sprintf(priced, "t3.medium", "Hrs", "0.0456000000")}, "2"
	if strings.Contains(string(body), "gp3") {
		list, next = []string{fmt.Sprintf(priced, "", "GB-Mo", "0.0924")}, ""
	} else if strings.Contains(string(body), "VPCPublicIPv4Address") {
		list, next = []string{fmt.Sprintf(address, "IdleAddress", "0.0090000000"), fmt.Sprintf(address, "InUseAddress", "0.0050000000")}, ""
	} else if ask.NextToken == "2" {
		list, next = []string{fmt.Sprintf(priced, "m7i.large", "Hrs", "0.1176000000"), fmt.Sprintf(priced, "m7i.large", "Hrs", "0.0000000000")}, ""
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"PriceList": list, "NextToken": next})
}

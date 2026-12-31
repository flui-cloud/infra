package fakeaws

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

func userView(t *thing) string {
	list := ""
	for k, v := range t.tags {
		list += el("member", el("Key", text(k)), el("Value", text(v)))
	}
	return el("UserName", t.id) + el("CreateDate", date(t.made)) + el("Tags", list)
}

func (c *Cloud) user(name string) (*thing, *refusal) {
	for _, t := range c.things {
		if t.kind == "user" && t.id == name && c.shown(t) {
			return t, nil
		}
	}
	return nil, &refusal{404, "NoSuchEntity", "The user with name " + name + " cannot be found."}
}

// global are the calls of STS and IAM.
func (c *Cloud) global(action string, form url.Values) (string, *refusal) {
	name := form.Get("UserName")
	switch action {
	case "GetCallerIdentity":
		return el("Account", Account), nil
	case "ListUsers":
		list := ""
		for _, t := range c.things {
			if t.kind == "user" && c.shown(t) && strings.HasPrefix(t.f["path"], form.Get("PathPrefix")) {
				list += el("member", el("UserName", t.id), el("CreateDate", date(t.made)))
			}
		}
		return el("Users", list) + el("IsTruncated", "false"), nil
	case "CreateUser":
		if slices.ContainsFunc(c.things, func(t *thing) bool { return t.kind == "user" && t.id == name }) {
			return "", &refusal{409, "EntityAlreadyExists", "exists"}
		}
		l := tags{}
		for i := 1; form.Has("Tags.member." + strconv.Itoa(i) + ".Key"); i++ {
			at := "Tags.member." + strconv.Itoa(i)
			l[form.Get(at+".Key")] = form.Get(at + ".Value")
		}
		c.add("user", "", "user", l, map[string]string{"path": form.Get("Path")}).id = name
		return "", nil
	}
	u, no := c.user(name)
	if no != nil {
		return "", no
	}
	switch action {
	case "GetUser":
		return el("User", userView(u)), nil
	case "PutUserPolicy":
		u.f["policy"] = form.Get("PolicyDocument")
	case "DeleteUserPolicy":
		if u.f["policy"] == "" {
			return "", &refusal{404, "NoSuchEntity", "no policy"}
		}
		u.f["policy"] = ""
	case "ListAccessKeys":
		list := ""
		for _, k := range c.keys[name] {
			list += el("member", el("AccessKeyId", k))
		}
		return el("AccessKeyMetadata", list), nil
	case "CreateAccessKey":
		if len(c.keys[name]) == 2 {
			return "", &refusal{409, "LimitExceeded", "Cannot exceed quota for AccessKeysPerUser: 2"}
		}
		c.next++
		id := fmt.Sprintf("AKIASTORAGE%d", c.next)
		c.keys[name] = append(c.keys[name], id)
		return el("AccessKey", el("AccessKeyId", id), el("SecretAccessKey", "storage-secret-"+id)), nil
	case "DeleteAccessKey":
		c.keys[name] = slices.DeleteFunc(c.keys[name], func(k string) bool { return k == form.Get("AccessKeyId") })
	case "DeleteUser":
		if len(c.keys[name]) > 0 || u.f["policy"] != "" {
			return "", &refusal{409, "DeleteConflict", "Cannot delete entity, must detach all policies first."}
		}
		c.drop(u)
	default:
		return "", refuse("InvalidAction", action)
	}
	return "", nil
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

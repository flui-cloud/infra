// Package fakeaws simulates the parts of AWS the module uses. Like the real
// one it shows a new thing late, goes on showing a server after it is gone,
// remembers request tokens, and refuses to delete what something else uses.
package fakeaws

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

const (
	KeyID   = "FAKEACCESSKEY"
	Secret  = "fake-secret-0123456789"
	Account = "123456789012"
)

// Regions are the ones the account has turned on.
var Regions = []string{"eu-south-1", "us-east-1"}

type Faults struct {
	HangAtWrite, FailAtWrite int
	Hidden, Ready            time.Duration
	// Apart is how long making a server does not know what lists already show.
	Apart time.Duration
	// NoRoom accepts a new server and ends it right after.
	NoRoom bool
	// Denied are the actions the key may not do, or "action@region".
	Denied []string
	// Untagged keys may make things but not tag them.
	Untagged bool
}

type tags map[string]string

type thing struct {
	kind, region, id string
	made             time.Time
	tags             tags
	// f are its other properties, by the name EC2 filters them with.
	f map[string]string
	// ended is when it was asked to go, for what does not go at once.
	ended  time.Time
	groups []string
	lines  map[string]bool
}

type Cloud struct {
	mu     sync.Mutex
	things []*thing
	faults Faults
	writes int
	next   int
	tokens map[string]*thing
	asked  map[string]string
	keys   map[string][]string
	// Calls are the changes asked for, in order, and Forms what they carried.
	Calls []string
	Forms []url.Values
}

func New() *Cloud {
	c := &Cloud{tokens: map[string]*thing{}, asked: map[string]string{}, keys: map[string][]string{}}
	for _, r := range Regions {
		v := c.network(r, "172.31.0.0/16", nil)
		v.f["is-default"] = "true"
		for i, zone := range "abc" {
			c.add("subnet", r, "subnet", nil, map[string]string{"vpc-id": v.id, "cidr-block": fmt.Sprintf("172.31.%d.0/20", 16*i), "availability-zone": r + string(zone), "default": "1"})
		}
	}
	return c
}

func (c *Cloud) SetFaults(f Faults) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults, c.writes = f, 0
}

// AccessKeys counts the keys of all users.
func (c *Cloud) AccessKeys() (n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range c.keys {
		n += len(k)
	}
	return n
}

func (c *Cloud) Writes() int { c.mu.Lock(); defer c.mu.Unlock(); return c.writes }

// Vanish takes everything of a kind away at once.
func (c *Cloud) Vanish(kind string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.things = slices.DeleteFunc(c.things, func(t *thing) bool { return t.kind == kind })
}

// Things names what the account holds, shown or not.
func (c *Cloud) Things() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []string{}
	for _, t := range c.things {
		if t.kind == "key-pair" || t.f["is-default"] == "true" || t.f["default"] != "" || c.gone(t) {
			continue
		}
		out = append(out, t.kind+" "+t.id+" "+t.tags["Name"])
	}
	return out
}

// Default is the network a region has from the start.
func (c *Cloud) Default(region string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.things {
		if t.region == region && t.f["is-default"] == "true" {
			return t.id
		}
	}
	return ""
}

// AddKey puts a key there that nobody marked.
func (c *Cloud) AddKey(region, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.add("key-pair", region, "key", nil, map[string]string{"key-name": name, "key": "ssh-ed25519 CCCC"})
}

// End takes a server away as a failure of its machine would.
func (c *Cloud) End(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.things {
		if t.id == id {
			t.ended = time.Now()
		}
	}
}

// Asked is how many times an action went through.
func (c *Cloud) Asked(action string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, a := range c.Calls {
		if a == action {
			n++
		}
	}
	return n
}

// Form is what the last such action carried.
func (c *Cloud) Form(action string) url.Values {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.Calls) - 1; i >= 0; i-- {
		if c.Calls[i] == action {
			return c.Forms[i]
		}
	}
	return nil
}

func (c *Cloud) add(kind, region, prefix string, t tags, f map[string]string) *thing {
	c.next++
	if f == nil {
		f = map[string]string{}
	}
	one := &thing{kind: kind, region: region, id: fmt.Sprintf("%s-%017x", prefix, c.next), made: time.Now(), tags: t, f: f}
	c.things = append(c.things, one)
	return one
}

func (c *Cloud) network(region, cidr string, t tags) *thing {
	v := c.add("vpc", region, "vpc", t, map[string]string{"cidr-block": cidr, "is-default": "false"})
	g := c.add("security-group", region, "sg", nil, map[string]string{"vpc-id": v.id, "group-name": "default", "default": "1"})
	g.lines = map[string]bool{"out|-1|-1|-1|0.0.0.0/0|": true}
	c.add("route-table", region, "rtb", nil, map[string]string{"vpc-id": v.id, "association.main": "true", "default": "1"})
	return v
}

func (c *Cloud) drop(t *thing) {
	c.things = slices.DeleteFunc(c.things, func(o *thing) bool { return o == t })
}

func (c *Cloud) ready(t *thing) bool { return time.Since(t.made) >= c.faults.Ready }

// gone says a server has ended. AWS goes on listing it.
func (c *Cloud) gone(t *thing) bool {
	return t.kind == "instance" && !t.ended.IsZero() && time.Since(t.ended) >= c.faults.Ready
}

func (c *Cloud) state(t *thing) string {
	switch {
	case c.gone(t):
		return "terminated"
	case !t.ended.IsZero():
		return "shutting-down"
	case !c.ready(t):
		return "pending"
	case t.f["power"] != "":
		return t.f["power"]
	}
	return "running"
}

func (c *Cloud) shown(t *thing) bool {
	return t.f["default"] != "" || t.f["is-default"] == "true" || time.Since(t.made) >= c.faults.Hidden
}

type refusal struct {
	status  int
	code    string
	message string
}

func refuse(code, message string) *refusal { return &refusal{400, code, message} }

func (c *Cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	service, region, good := signed(r, body)
	if !good {
		fail(w, service, &refusal{403, "SignatureDoesNotMatch", "The request signature we calculated does not match."})
		return
	}
	if service == "pricing" || service == "freetier" {
		c.json(w, r, body)
		return
	}
	form, _ := url.ParseQuery(string(body))
	action := form.Get("Action")
	c.mu.Lock()
	if c.faults.Untagged && form.Has("TagSpecification.1.ResourceType") {
		c.mu.Unlock()
		fail(w, service, &refusal{403, "UnauthorizedOperation", "You are not authorized to perform this operation. User: arn:aws:iam::" + Account +
			":user/me is not authorized to perform: ec2:CreateTags on resource: arn:aws:ec2:" + region + ":" + Account + ":vpc/* because no identity-based policy allows the ec2:CreateTags action."})
		return
	}
	if slices.Contains(c.faults.Denied, action) || slices.Contains(c.faults.Denied, action+"@"+region) {
		c.mu.Unlock()
		code := map[bool]string{true: "UnauthorizedOperation", false: "AccessDenied"}[service == "ec2"]
		fail(w, service, &refusal{403, code, "User: arn:aws:iam::" + Account + ":user/me is not authorized."})
		return
	}
	reading := strings.HasPrefix(action, "Describe") || strings.HasPrefix(action, "Get") || strings.HasPrefix(action, "List")
	var out string
	var no *refusal
	if service == "ec2" {
		out, no = c.ec2(action, region, form)
	} else {
		out, no = c.global(action, form)
	}
	hang, broken := false, false
	if no == nil && !reading {
		c.writes++
		c.Calls, c.Forms = append(c.Calls, action), append(c.Forms, form)
		hang, broken = c.writes == c.faults.HangAtWrite, c.writes == c.faults.FailAtWrite
	}
	c.mu.Unlock()
	switch {
	case hang:
		<-r.Context().Done()
	case broken:
		fail(w, service, &refusal{503, "Unavailable", ""})
	case no != nil:
		fail(w, service, no)
	case service == "ec2":
		fmt.Fprintf(w, "<%sResponse>%s</%sResponse>", action, out, action)
	default:
		fmt.Fprintf(w, "<%sResponse><%sResult>%s</%sResult></%sResponse>", action, action, out, action, action)
	}
}

// signed checks the request the way AWS does: by signing again, with the
// library's own signer, the headers the request says it signed.
func signed(r *http.Request, body []byte) (service, region string, good bool) {
	given := r.Header.Get("Authorization")
	_, rest, _ := strings.Cut(given, "Credential=")
	scope := strings.Split(strings.SplitN(rest, ",", 2)[0], "/")
	if len(scope) != 5 || scope[0] != KeyID {
		return "ec2", "", false
	}
	at, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	if err != nil {
		return scope[3], scope[2], false
	}
	again := &http.Request{Method: r.Method, URL: &url.URL{Scheme: "http", Host: r.Host, Path: r.URL.Path}, Host: r.Host, Header: http.Header{}}
	_, names, _ := strings.Cut(given, "SignedHeaders=")
	for _, name := range strings.Split(strings.SplitN(names, ",", 2)[0], ";") {
		if name == "content-length" {
			again.ContentLength = r.ContentLength
		} else if name != "host" {
			again.Header[http.CanonicalHeaderKey(name)] = r.Header.Values(name)
		}
	}
	sum := sha256.Sum256(body)
	err = v4.NewSigner().SignHTTP(r.Context(), sdk.Credentials{AccessKeyID: KeyID, SecretAccessKey: Secret}, again, hex.EncodeToString(sum[:]), scope[3], scope[2], at)
	return scope[3], scope[2], err == nil && again.Header.Get("Authorization") == given
}

func fail(w http.ResponseWriter, service string, no *refusal) {
	w.WriteHeader(no.status)
	if service == "ec2" {
		fmt.Fprintf(w, "<Response><Errors><Error><Code>%s</Code><Message>%s</Message></Error></Errors></Response>", no.code, no.message)
		return
	}
	fmt.Fprintf(w, "<ErrorResponse><Error><Code>%s</Code><Message>%s</Message></Error></ErrorResponse>", no.code, no.message)
}

func el(name string, parts ...any) string {
	return "<" + name + ">" + fmt.Sprint(parts...) + "</" + name + ">"
}

func text(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func tagSet(t tags) string {
	out := ""
	for _, k := range slices.Sorted(maps.Keys(t)) {
		out += el("item", el("key", text(k)), el("value", text(t[k])))
	}
	return el("tagSet", out)
}

func date(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func values(form url.Values, name string) []string {
	out := []string{}
	for i := 1; form.Has(name + "." + strconv.Itoa(i)); i++ {
		out = append(out, form.Get(name+"."+strconv.Itoa(i)))
	}
	return out
}

func labelled(form url.Values) tags {
	out := tags{}
	for i := 1; ; i++ {
		at := "TagSpecification.1.Tag." + strconv.Itoa(i)
		if !form.Has(at + ".Key") {
			return out
		}
		out[form.Get(at+".Key")] = form.Get(at + ".Value")
	}
}

// matching answers a list. A filter it does not know is refused: AWS would
// refuse it too, or worse, match nothing.
func (c *Cloud) matching(kind, region string, form url.Values) ([]*thing, *refusal) {
	out := []*thing{}
	for _, t := range c.things {
		if t.kind != kind || t.region != region || !c.shown(t) {
			continue
		}
		keep := true
		for i := 1; form.Has("Filter." + strconv.Itoa(i) + ".Name"); i++ {
			at := "Filter." + strconv.Itoa(i)
			name := form.Get(at + ".Name")
			have, known := c.property(t, name)
			if !known {
				return nil, refuse("InvalidParameterValue", "The filter '"+name+"' is invalid")
			}
			keep = keep && slices.ContainsFunc(values(form, at+".Value"), func(want string) bool {
				return slices.ContainsFunc(have, func(h string) bool { ok, _ := path.Match(want, h); return ok || h == want })
			})
		}
		if keep {
			out = append(out, t)
		}
	}
	return out, nil
}

func (c *Cloud) property(t *thing, name string) ([]string, bool) {
	if label, found := strings.CutPrefix(name, "tag:"); found {
		if v, there := t.tags[label]; there {
			return []string{v}, true
		}
		return nil, true
	}
	switch name {
	case t.kind + "-id", map[string]string{"elastic-ip": "allocation-id", "security-group": "group-id"}[t.kind]:
		return []string{t.id}, true
	case "instance-state-name":
		return []string{c.state(t)}, true
	case "instance.group-id":
		return t.groups, true
	case "attachment.vpc-id", "attachment.instance-id", "instance-id":
		return []string{t.f["joined"]}, true
	}
	v, known := t.f[name]
	return []string{v}, known
}

// one finds what an action is about.
func (c *Cloud) one(kind, region, id, code string) (*thing, *refusal) {
	for _, t := range c.things {
		if t.kind == kind && t.region == region && t.id == id && c.shown(t) && !c.gone(t) {
			return t, nil
		}
	}
	return nil, refuse(code+".NotFound", "The ID '"+id+"' does not exist")
}

// living are the servers that still hold on to something.
func (c *Cloud) living(property, value string) int {
	n := 0
	for _, t := range c.things {
		if t.kind == "instance" && !c.gone(t) && (t.f[property] == value || property == "group" && slices.Contains(t.groups, value)) {
			n++
		}
	}
	return n
}

func (c *Cloud) holding(kind, property, value string) int {
	n := 0
	for _, t := range c.things {
		if t.kind == kind && t.f[property] == value && t.f["default"] == "" {
			n++
		}
	}
	return n
}

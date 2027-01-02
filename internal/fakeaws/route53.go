package fakeaws

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Zone is the public domain of the account. Hidden is one only its own
// networks see, and Twice one it holds two times.
const (
	Zone   = "example.test"
	Hidden = "inside.test"
	Twice  = "twice.test"
)

var hosted = []struct {
	id, name string
	private  bool
}{{"Z1", Zone, false}, {"Z2", Hidden, true}, {"Z3", Zone, true}, {"Z4", Twice, false}, {"Z5", Twice, false}}

type recordSet struct {
	Name, Type    string
	TTL           int64
	Values        []string `xml:"ResourceRecords>ResourceRecord>Value"`
	alias, weight string
	zone          string
}

func firstRecords() []*recordSet {
	return []*recordSet{
		{zone: "Z1", Name: Zone, Type: "A", TTL: 300, Values: []string{"203.0.113.10", "203.0.113.11"}},
		{zone: "Z1", Name: Zone, Type: "NS", TTL: 172800, Values: []string{"ns-1.awsdns-01.org."}},
		{zone: "Z1", Name: "www." + Zone, Type: "CNAME", TTL: 300, Values: []string{"example.test."}},
		{zone: "Z1", Name: "shop." + Zone, Type: "A", alias: "shop.elb.amazonaws.com."},
		{zone: "Z1", Name: "near." + Zone, Type: "A", TTL: 60, Values: []string{"203.0.113.50"}, weight: "near"},
	}
}

// order is how Route 53 lists names: by their parts, from the last one.
func (s *recordSet) order() string { return reversed(s.Name) + " " + s.Type }

func reversed(name string) string {
	parts := strings.Split(strings.TrimSuffix(strings.ToLower(name), "."), ".")
	slices.Reverse(parts)
	return strings.Join(parts, ".")
}

func (s *recordSet) xml() string {
	out := el("Name", text(strings.ReplaceAll(s.Name, "*", `\052`)+"."), "") + el("Type", s.Type)
	if s.weight != "" {
		out += el("SetIdentifier", s.weight) + el("Weight", 10)
	}
	if s.alias != "" {
		return el("ResourceRecordSet", out, el("AliasTarget", el("HostedZoneId", "Z9"), el("DNSName", s.alias), el("EvaluateTargetHealth", false)))
	}
	values := ""
	for _, v := range s.Values {
		values += el("ResourceRecord", el("Value", text(v)))
	}
	return el("ResourceRecordSet", out, el("TTL", s.TTL), el("ResourceRecords", values))
}

func (c *Cloud) route53(w http.ResponseWriter, r *http.Request, body []byte) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/2013-04-01/"), "/")
	id := strings.TrimSuffix(strings.TrimPrefix(rest, "hostedzone/"), "/rrset")
	action, handle := "ListHostedZones", func() (string, *refusal) { return zones(""), nil }
	switch {
	case rest == "hostedzonesbyname":
		action, handle = "ListHostedZonesByName", func() (string, *refusal) { return zones(r.URL.Query().Get("dnsname")), nil }
	case strings.HasSuffix(rest, "/rrset") && r.Method == http.MethodGet:
		action, handle = "ListResourceRecordSets", func() (string, *refusal) { return c.listSets(id, r.URL.Query()) }
	case strings.HasSuffix(rest, "/rrset"):
		action, handle = "ChangeResourceRecordSets", func() (string, *refusal) { return c.changeSets(id, body) }
	}
	c.mu.Lock()
	var out string
	no := &refusal{403, "AccessDenied", "User: arn:aws:iam::" + Account + ":user/me is not authorized to perform: route53:" + action + " on resource: arn:aws:route53:::hostedzone/" + id}
	switch {
	case c.faults.Hurried > 0:
		c.faults.Hurried--
		no = &refusal{400, "Throttling", "Rate exceeded"}
	case !slices.Contains(c.faults.Denied, action):
		out, no = handle()
	}
	if no == nil && r.Method == http.MethodPost {
		c.writes++
		c.Calls = append(c.Calls, action)
		c.Forms = append(c.Forms, nil)
	}
	c.mu.Unlock()
	switch {
	case no != nil && no.code == "InvalidChangeBatch":
		w.WriteHeader(no.status)
		fmt.Fprintf(w, `<InvalidChangeBatch xmlns="https://route53.amazonaws.com/doc/2013-04-01/"><Messages><Message>%s</Message></Messages></InvalidChangeBatch>`, text(no.message))
	case no != nil:
		fail(w, "route53", no)
	default:
		_, _ = io.WriteString(w, el(action+"Response", out))
	}
}

func zones(from string) string {
	out := ""
	for _, z := range hosted {
		if from == "" || reversed(z.name) >= reversed(from) {
			out += el("HostedZone", el("Id", "/hostedzone/"+z.id), el("Name", z.name+"."), el("CallerReference", "x"), el("Config", el("PrivateZone", z.private)), el("ResourceRecordSetCount", 5))
		}
	}
	return el("HostedZones", out) + el("IsTruncated", false) + el("MaxItems", 100)
}

func (c *Cloud) listSets(zone string, ask map[string][]string) (string, *refusal) {
	from := ""
	if name := strings.Join(ask["name"], ""); name != "" {
		from = reversed(name) + " " + strings.Join(ask["type"], "")
	}
	found := []*recordSet{}
	for _, s := range c.sets {
		if s.zone == zone && s.order() >= from {
			found = append(found, s)
		}
	}
	slices.SortFunc(found, func(a, b *recordSet) int { return strings.Compare(a.order(), b.order()) })
	// Small pages, so that the next one is always asked for.
	const page = 2
	more := len(found) > page
	out := ""
	for _, s := range found[:min(page, len(found))] {
		out += s.xml()
	}
	out = el("ResourceRecordSets", out) + el("IsTruncated", more) + el("MaxItems", page)
	if more {
		out += el("NextRecordName", found[page].Name+".") + el("NextRecordType", found[page].Type)
	}
	return out, nil
}

// changeSets makes every change of a batch, or none.
func (c *Cloud) changeSets(zone string, body []byte) (string, *refusal) {
	var ask struct {
		Changes []struct {
			Action string
			Set    recordSet `xml:"ResourceRecordSet"`
		} `xml:"ChangeBatch>Changes>Change"`
	}
	if err := xml.Unmarshal(body, &ask); err != nil {
		return "", refuse("InvalidInput", err.Error())
	}
	sets := slices.Clone(c.sets)
	for _, change := range ask.Changes {
		s := change.Set
		s.zone, s.Name = zone, strings.ToLower(strings.TrimSuffix(s.Name, "."))
		at := slices.IndexFunc(sets, func(o *recordSet) bool { return o.zone == zone && o.Name == s.Name && o.Type == s.Type })
		said := "[Tried to " + strings.ToLower(change.Action) + " resource record set [name='" + s.Name + ".', type='" + s.Type + "'] "
		switch {
		case s.TTL < 0 || len(s.Values) == 0:
			return "", refuse("InvalidChangeBatch", "[Invalid request]")
		case change.Action == "DELETE" && at < 0:
			return "", refuse("InvalidChangeBatch", said+"but it was not found]")
		case change.Action == "DELETE" && (sets[at].TTL != s.TTL || !slices.Equal(sets[at].Values, s.Values) || sets[at].alias+sets[at].weight != ""):
			return "", refuse("InvalidChangeBatch", said+"but the values provided do not match the current values]")
		case change.Action == "DELETE":
			sets = slices.Delete(sets, at, at+1)
		case change.Action != "CREATE":
			return "", refuse("InvalidInput", "action "+strconv.Quote(change.Action))
		case at >= 0:
			return "", refuse("InvalidChangeBatch", said+"but it already exists]")
		case slices.ContainsFunc(sets, func(o *recordSet) bool {
			return o.zone == zone && o.Name == s.Name && (o.Type == "CNAME" || s.Type == "CNAME")
		}):
			return "", refuse("InvalidChangeBatch", "[RRSet of type "+s.Type+" with DNS name "+s.Name+". is not permitted as it conflicts with other records with the same DNS name in zone]")
		default:
			sets = append(sets, &s)
		}
	}
	c.sets = sets
	return el("ChangeInfo", el("Id", "/change/C1"), el("Status", "PENDING"), el("SubmittedAt", "2027-01-02T00:00:00Z")), nil
}

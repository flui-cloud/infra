package fakeopenstack

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What opens the domains, which OVHcloud keeps apart from its servers.
const (
	ApplicationKey    = "fakeapplicationkey"
	ApplicationSecret = "fakeapplicationsecret0123456789"
	ConsumerKey       = "fakeconsumerkey0123456789"
	// Zone is the domain of the account.
	OwnDomain = "example.test"
)

// Record is one value of a domain as OVHcloud keeps it.
type Record struct {
	ID        int64  `json:"id"`
	FieldType string `json:"fieldType"`
	SubDomain string `json:"subDomain"`
	Target    string `json:"target"`
	TTL       int    `json:"ttl"`
	Zone      string `json:"zone"`
}

// Domains are the records written, and the ones the world sees: what is
// written goes online only when it is asked for.
type Domains struct {
	records, online []Record
	next            int64
	// StayOffline refuses that many times to put online what was written.
	StayOffline int
	// Denied are the changes the key has no right to: a method, or refresh.
	Denied []string
}

func (c *Cloud) domains() {
	c.Domains = &Domains{}
	for _, r := range []Record{{FieldType: "NS", Target: "dns10.ovh.net."}, {FieldType: "NS", Target: "ns10.ovh.net."}, {FieldType: "A", Target: "203.0.113.10"},
		{FieldType: "A", Target: "203.0.113.11"}, {FieldType: "CNAME", SubDomain: "www", Target: OwnDomain + "."}} {
		r.TTL = 300
		c.Domains.keep(r)
	}
	c.Domains.online = slices.Clone(c.Domains.records)
	c.mux.HandleFunc("GET /auth/time", func(w http.ResponseWriter, _ *http.Request) { answer(w, 200, time.Now().Unix()) })
	c.domain("GET /domain/zone", func(*http.Request, []byte) (int, any) { return 200, []string{OwnDomain} })
	c.domain("GET /domain/zone/{zone}/record", func(r *http.Request, _ []byte) (int, any) {
		ids, q := []int64{}, r.URL.Query()
		for _, one := range c.Domains.records {
			if (!q.Has("fieldType") || q.Get("fieldType") == one.FieldType) && (!q.Has("subDomain") || q.Get("subDomain") == one.SubDomain) {
				ids = append(ids, one.ID)
			}
		}
		return 200, ids
	})
	c.domain("POST /domain/zone/{zone}/record", func(_ *http.Request, body []byte) (int, any) {
		r := Record{}
		_ = json.Unmarshal(body, &r)
		if why := c.Domains.refused(r); why != "" {
			return 400, said("BadRequest", why)
		}
		return 200, c.Domains.keep(r)
	})
	c.domain("GET /domain/zone/{zone}/record/{id}", c.record(func(at int, _ []byte) (int, any) { return 200, c.Domains.records[at] }))
	c.domain("PUT /domain/zone/{zone}/record/{id}", c.record(func(at int, body []byte) (int, any) {
		r := c.Domains.records[at]
		_ = json.Unmarshal(body, &r)
		if why := c.Domains.refused(r); why != "" {
			return 400, said("BadRequest", why)
		}
		c.Domains.records[at] = r
		return 200, nil
	}))
	c.domain("DELETE /domain/zone/{zone}/record/{id}", c.record(func(at int, _ []byte) (int, any) {
		c.Domains.records = slices.Delete(c.Domains.records, at, at+1)
		return 200, nil
	}))
	c.domain("POST /domain/zone/{zone}/refresh", func(*http.Request, []byte) (int, any) {
		if c.Domains.StayOffline > 0 {
			c.Domains.StayOffline--
			return 500, said("InternalServerError", "Internal server error")
		}
		c.Domains.online = slices.Clone(c.Domains.records)
		return 200, nil
	})
}

func said(class, message string) M { return M{"class": "Client::" + class, "message": message} }

func (d *Domains) keep(r Record) Record {
	d.next++
	r.ID, r.Zone = d.next, OwnDomain
	d.records = append(d.records, r)
	return r
}

// refused says why OVHcloud does not take a record. The words are not its own.
func (d *Domains) refused(r Record) string {
	if r.FieldType == "TXT" && strings.Contains(r.Target, `" "`) {
		return "Invalid text"
	}
	for _, o := range d.records {
		if o.ID != r.ID && o.SubDomain == r.SubDomain && (o.FieldType == "CNAME" || r.FieldType == "CNAME") {
			return "A CNAME record cannot be beside another record"
		}
	}
	return ""
}

// AddRecord puts one there, online, that Flui did not write.
func (c *Cloud) AddRecord(r Record) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Domains.keep(r)
	c.Domains.online = slices.Clone(c.Domains.records)
}

// Online are the values the world sees for a name.
func (c *Cloud) Online(subDomain, fieldType string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []string{}
	for _, r := range c.Domains.online {
		if r.SubDomain == subDomain && r.FieldType == fieldType {
			out = append(out, r.Target)
		}
	}
	return out
}

func (c *Cloud) record(f func(at int, body []byte) (int, any)) func(*http.Request, []byte) (int, any) {
	return func(r *http.Request, body []byte) (int, any) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		at := slices.IndexFunc(c.Domains.records, func(o Record) bool { return o.ID == id })
		if at < 0 {
			return 404, said("NotFound", "This service does not exist")
		}
		return f(at, body)
	}
}

// domain checks the signature of a call as OVHcloud does, and counts a change
// of a record that went through.
func (c *Cloud) domain(pattern string, f func(*http.Request, []byte) (int, any)) {
	c.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		h := r.Header
		sum := sha1.Sum(fmt.Appendf(nil, "%s+%s+%s+http://%s%s+%s+%s", ApplicationSecret, ConsumerKey, r.Method, r.Host, r.URL.RequestURI(), body, h.Get("X-Ovh-Timestamp")))
		switch {
		case h.Get("X-Ovh-Application") != ApplicationKey:
			answer(w, 403, said("Forbidden", "This application key is invalid"))
			return
		case h.Get("X-Ovh-Consumer") != ConsumerKey:
			answer(w, 403, said("Forbidden", "This credential does not exist"))
			return
		case h.Get("X-Ovh-Signature") != "$1$"+hex.EncodeToString(sum[:]):
			answer(w, 400, said("BadRequest", "Invalid signature"))
			return
		}
		c.mu.Lock()
		if slices.Contains(c.Domains.Denied, r.Method) || strings.HasSuffix(pattern, "/refresh") && slices.Contains(c.Domains.Denied, "refresh") {
			c.mu.Unlock()
			answer(w, 403, said("Forbidden", "This call has not been granted"))
			return
		}
		status, out := 404, any(said("NotFound", "This service does not exist"))
		if z := r.PathValue("zone"); z == "" || z == OwnDomain {
			status, out = f(r, body)
		}
		hang, fail := false, false
		if status < 300 && r.Method != http.MethodGet && !strings.HasSuffix(pattern, "/refresh") {
			c.writes++
			hang, fail = c.writes == c.faults.HangAtWrite, c.writes == c.faults.FailAtWrite
		}
		c.mu.Unlock()
		switch {
		case hang:
			<-r.Context().Done()
		case fail:
			answer(w, 503, nil)
		default:
			answer(w, status, out)
		}
	})
}

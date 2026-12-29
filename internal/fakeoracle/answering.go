package fakeoracle

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Opc-Request-Id", "request-1")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func fail(w http.ResponseWriter, f Failure) {
	answer(w, f.Status, M{"code": f.Code, "message": f.Message})
}

func hidden() *Failure {
	return &Failure{404, "NotAuthorizedOrNotFound", "Authorization failed or requested resource not found."}
}

func invalid(what string) *Failure { return &Failure{400, "InvalidParameter", what} }

func busy(t *thing) *Failure {
	return &Failure{409, "IncorrectState", "The " + t.kind + " " + t.id + " is in the state " + t.state() + "."}
}

func used(t *thing, by string) *Failure {
	return &Failure{409, "Conflict", "The " + t.kind + " " + t.id + " references the " + by + "."}
}

var aPart = regexp.MustCompile(`(\w+)="([^"]*)"`)

// signed checks what the library signs: what is asked, when, where, and what
// it carries.
func (c *Cloud) signed(r *http.Request, body []byte) bool {
	said := map[string]string{}
	for _, m := range aPart.FindAllStringSubmatch(strings.TrimPrefix(r.Header.Get("Authorization"), "Signature "), -1) {
		said[m[1]] = m[2]
	}
	signed := strings.Fields(said["headers"])
	needs := []string{"date", "(request-target)", "host"}
	if r.Method != http.MethodGet && r.Method != http.MethodDelete {
		needs = append(needs, "x-content-sha256", "content-length", "content-type")
	}
	for _, one := range needs {
		if !slices.Contains(signed, one) {
			return false
		}
	}
	lines := []string{}
	for _, one := range signed {
		switch one {
		case "(request-target)":
			lines = append(lines, one+": "+strings.ToLower(r.Method)+" "+r.URL.RequestURI())
		case "host":
			lines = append(lines, "host: "+r.Host)
		case "content-length":
			lines = append(lines, one+": "+strconv.Itoa(len(body)))
		default:
			lines = append(lines, one+": "+r.Header.Get(one))
		}
	}
	at, err := http.ParseTime(r.Header.Get("Date"))
	sum := sha256.Sum256(body)
	if carried := r.Header.Get("X-Content-Sha256"); err != nil || time.Since(at).Abs() > 5*time.Minute || carried != "" && carried != base64.StdEncoding.EncodeToString(sum[:]) {
		return false
	}
	signature, err := base64.StdEncoding.DecodeString(said["signature"])
	all := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return err == nil && said["keyId"] == Tenancy+"/"+User+"/"+c.print() && rsa.VerifyPKCS1v15(&c.key.PublicKey, crypto.SHA256, all[:], signature) == nil
}

func (c *Cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/prices" {
		c.prices(w)
		return
	}
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	if !c.signed(r, body) {
		fail(w, Failure{401, "NotAuthenticated", "The required information to complete authentication was not provided or was incorrect."})
		return
	}
	c.mu.Lock()
	c.tick()
	c.mu.Unlock()
	c.mux.ServeHTTP(w, r)
}

const base = "/{region}/20160918/"

// change does a write under the lock, unless a fault is due. name is what it
// is called in Calls. The same token gets the same answer, and changes
// nothing.
func (c *Cloud) change(pattern, name string, do func(region string, r *http.Request, body M) (*thing, *Failure)) {
	method, path, _ := strings.Cut(pattern, " ")
	c.mux.HandleFunc(method+" "+base+path, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := M{}
		_ = json.Unmarshal(raw, &body)
		c.mu.Lock()
		token := r.Header.Get("Opc-Retry-Token")
		if before, there := c.tokens[name+token]; there && token != "" {
			defer c.mu.Unlock()
			if before.body != string(raw) {
				fail(w, Failure{409, "InvalidatedRetryToken", "The token was used for something else."})
				return
			}
			answer(w, 200, before.made.f)
			return
		}
		if waiting := c.faults.Refused[name]; len(waiting) > 0 {
			c.faults.Refused[name] = waiting[1:]
			c.mu.Unlock()
			fail(w, waiting[0])
			return
		}
		made, failure := (*thing)(nil), tagged(body)
		if c.faults.NoDeleting && method == http.MethodDelete {
			failure = hidden()
		}
		if failure == nil {
			made, failure = do(r.PathValue("region"), r, body)
		}
		if failure != nil {
			c.mu.Unlock()
			fail(w, *failure)
			return
		}
		if token != "" {
			c.tokens[name+token] = asked{string(raw), made}
		}
		c.Calls, c.Bodies = append(c.Calls, name), append(c.Bodies, body)
		c.writes++
		hang, broken := c.writes == c.faults.HangAtWrite, c.writes == c.faults.FailAtWrite
		var out []byte
		if made != nil {
			out, _ = json.Marshal(made.f)
		}
		c.mu.Unlock()
		switch {
		case hang:
			<-r.Context().Done()
		case broken:
			fail(w, Failure{500, "InternalServerError", "Internal server error."})
		case out == nil:
			answer(w, 204, nil)
		default:
			answer(w, 200, json.RawMessage(out))
		}
	})
}

// tagged checks the labels of something new.
func tagged(body M) *Failure {
	tags := fields(body["freeformTags"])
	if len(tags) > 10 {
		return invalid("At most 10 freeform tags")
	}
	for k, v := range tags {
		if len(k) > 100 || len(text(v)) > 256 {
			return invalid("The tag " + k + " is too long")
		}
	}
	return nil
}

// of runs a change on a thing that has to be there.
func (c *Cloud) of(kind string, do func(t *thing, r *http.Request, body M) *Failure) func(string, *http.Request, M) (*thing, *Failure) {
	return func(region string, r *http.Request, body M) (*thing, *Failure) {
		t := c.get(kind, r.PathValue("id"))
		if t == nil || !c.shown(t) || t.region != region {
			return nil, hidden()
		}
		return t, do(t, r, body)
	}
}

// ending is a deletion: the thing is gone a little later, and listed on.
func (c *Cloud) ending(kind string, check func(t *thing) *Failure, after func(t *thing)) func(string, *http.Request, M) (*thing, *Failure) {
	remove := c.of(kind, func(t *thing, _ *http.Request, _ M) *Failure {
		if t.then != "" {
			return busy(t)
		}
		if refused := check(t); refused != nil {
			return refused
		}
		t.turn("TERMINATING", "TERMINATED", func() {
			if after != nil {
				after(t)
			}
		})
		return nil
	})
	return func(region string, r *http.Request, body M) (*thing, *Failure) {
		_, refused := remove(region, r, body)
		return nil, refused
	}
}

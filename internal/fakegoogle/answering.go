// Package fakegoogle simulates the parts of Compute Engine and Cloud Billing
// the module uses. Like the real one it accepts almost every change at once
// and finishes it later, sometimes with an error, keeps each name to one thing
// only, and refuses to delete what something else still uses.
package fakegoogle

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func number(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(n)
		return i
	}
	return 0
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func fail(w http.ResponseWriter, f Failure) {
	answer(w, f.Status, M{"error": M{"code": f.Status, "message": f.Message, "errors": []M{{"message": f.Message, "domain": "global", "reason": f.Reason}}}})
}

func notFound(what string) *Failure {
	return &Failure{404, "notFound", "The resource 'projects/" + Project + "/" + what + "' was not found"}
}

// signed checks the proof the module makes by itself.
func (c *Cloud) signed(r *http.Request) bool {
	parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
	if len(parts) != 3 {
		return false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	said, worse := base64.RawURLEncoding.DecodeString(parts[1])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || worse != nil || rsa.VerifyPKCS1v15(&c.key.PublicKey, crypto.SHA256, sum[:], signature) != nil {
		return false
	}
	var claims struct {
		Iss, Scope string
		Exp        int64
	}
	scope := "/auth/compute"
	if strings.HasPrefix(r.URL.Path, "/dns/") {
		scope = "/auth/ndev.clouddns.readwrite"
	}
	return json.Unmarshal(said, &claims) == nil && claims.Iss == Email && claims.Exp > time.Now().Unix() && strings.Contains(claims.Scope, scope)
}

func (c *Cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !c.signed(r) {
		fail(w, Failure{401, "authError", "Request had invalid authentication credentials."})
		return
	}
	c.mu.Lock()
	off := c.faults.Off
	c.mu.Unlock()
	service := "compute"
	switch {
	case strings.HasPrefix(r.URL.Path, "/v1/"):
		service = "cloudbilling"
	case strings.HasPrefix(r.URL.Path, "/dns/"):
		service = "dns"
	}
	if slices.Contains(off, service) {
		answer(w, 403, M{"error": M{"code": 403, "message": service + " has not been used in project " + Project + " before or it is disabled.", "status": "PERMISSION_DENIED",
			"details": []M{{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "SERVICE_DISABLED"}}}})
		return
	}
	c.mux.ServeHTTP(w, r)
}

func (c *Cloud) job(where string, target uint64, failure *Failure) M {
	c.next++
	j := job{name: "operation-" + strconv.FormatUint(c.next, 10), where: where, target: target, made: time.Now(), failure: failure}
	c.jobs = append(c.jobs, j)
	return c.told(j)
}

func (c *Cloud) told(j job) M {
	out := M{"kind": "compute#operation", "name": j.name, "targetId": strconv.FormatUint(j.target, 10), "status": "RUNNING", "selfLink": front + j.where + "/operations/" + j.name}
	switch {
	case strings.HasPrefix(j.where, "zones/"):
		out["zone"] = front + j.where
	case strings.HasPrefix(j.where, "regions/"):
		out["region"] = front + j.where
	}
	if time.Since(j.made) >= max(c.faults.Ready, c.faults.Hidden) {
		out["status"] = "DONE"
		if j.failure != nil {
			out["httpErrorStatusCode"] = j.failure.Status
			out["error"] = M{"errors": []M{{"code": j.failure.Reason, "message": j.failure.Message}}}
		}
	}
	return out
}

// change does a write under the lock and answers the work it begins, unless a
// fault is due. name is what it is called in Calls.
func (c *Cloud) change(pattern, name string, do func(where string, r *http.Request, body M) (uint64, *Failure)) {
	c.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		body := M{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		c.mu.Lock()
		if waiting := c.faults.Refused[name]; len(waiting) > 0 {
			c.faults.Refused[name] = waiting[1:]
			c.mu.Unlock()
			fail(w, waiting[0])
			return
		}
		where := whereOf(r)
		var out M
		if waiting := c.faults.Late[name]; len(waiting) > 0 {
			c.faults.Late[name] = waiting[1:]
			c.next++
			out = c.job(where, c.next, &waiting[0])
		} else {
			target, failure := do(where, r, body)
			if failure != nil {
				c.mu.Unlock()
				fail(w, *failure)
				return
			}
			out = c.job(where, target, nil)
		}
		c.Calls, c.Bodies = append(c.Calls, name), append(c.Bodies, body)
		c.writes++
		hang, broken := c.writes == c.faults.HangAtWrite, c.writes == c.faults.FailAtWrite
		c.mu.Unlock()
		switch {
		case hang:
			<-r.Context().Done()
		case broken:
			fail(w, Failure{503, "backendError", "Internal error. Please try again."})
		default:
			answer(w, 200, out)
		}
	})
}

func whereOf(r *http.Request) string {
	if zone := r.PathValue("zone"); zone != "" {
		return "zones/" + zone
	}
	if region := r.PathValue("region"); region != "" {
		return "regions/" + region
	}
	return "global"
}

var (
	aName   = regexp.MustCompile(`^[a-z](?:[-a-z0-9]{0,61}[a-z0-9])?$`)
	aRegexp = regexp.MustCompile(`^name eq "(.*)"$`)
)

// chosen reads the only filter the module uses. Another is refused.
func chosen(filter string) (func(M) bool, error) {
	if filter == "" {
		return func(M) bool { return true }, nil
	}
	if m := aRegexp.FindStringSubmatch(filter); m != nil {
		exp, err := regexp.Compile("^(?:" + m[1] + ")$")
		return func(v M) bool { return exp.MatchString(text(v["name"])) }, err
	}
	return nil, fmt.Errorf("invalid value for field 'filter': %q", filter)
}

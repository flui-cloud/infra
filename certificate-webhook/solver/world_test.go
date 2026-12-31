package solver

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cert-manager/cert-manager/pkg/acme/webhook/apis/acme/v1alpha1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/client-go/rest"

	"github.com/flui-cloud/infra/certificate-webhook/host"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakecloud"
)

const (
	namespace = "cert-manager"
	zone      = "example.test"
	first     = "LoqXcYV8q5ONbJQxbmR7SCTNo3tiAXDfowyjxAjEuX0"
	second    = "evaGxfADs6pSRb2LAv9IZf17Dt3juxGJ-PCt92wr-oA"
)

// modules lays the real programs out as the image does. A field added to a
// form lets a test point a module at a simulator.
func modules(t *testing.T, added map[string]*contract.ConnectionField) host.Library {
	t.Helper()
	folder := t.TempDir()
	for provider, field := range added {
		home := filepath.Join(folder, provider, "0.1.0")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		program := filepath.Join(home, "flui-provider-"+provider)
		build := exec.Command("go", "build", "-o", program, "./cmd/flui-provider-"+provider)
		build.Dir = "../.."
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		raw, err := exec.Command(program, "describe").Output()
		if err != nil {
			t.Fatal(err)
		}
		if field != nil {
			var d contract.Descriptor
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Fatal(err)
			}
			d.Connection.Fields = append(d.Connection.Fields, *field)
			if raw, err = json.Marshal(d); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(home, "descriptor.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l, err := host.Open(folder)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// cluster is as much of a Kubernetes API as the component uses.
type cluster struct {
	mu      sync.Mutex
	secrets map[string]map[string]string
	asked   []string
	url     string
}

func newCluster(t *testing.T) *cluster {
	c := &cluster{secrets: map[string]map[string]string{}}
	s := httptest.NewServer(c)
	t.Cleanup(func() { s.CloseClientConnections(); s.Close() })
	c.url = s.URL
	return c
}

func (c *cluster) put(name string, data map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.secrets[namespace+"/"+name] = data
}

func (c *cluster) remove(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.secrets, namespace+"/"+name)
}

func (c *cluster) requests() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

type object = map[string]any

func (c *cluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Query().Get("watch") != "" {
		w.WriteHeader(200)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, r.Method+" "+r.URL.Path)
	say := func(status int, body object) { w.WriteHeader(status); _ = json.NewEncoder(w).Encode(body) }
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && len(parts) == 6 && parts[4] == "secrets":
		if !strings.HasPrefix(parts[5], "flui-dns-") {
			say(403, object{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403, "message": "secrets \"" + parts[5] + "\" is forbidden"})
			return
		}
		found, ok := c.secrets[parts[3]+"/"+parts[5]]
		if !ok {
			say(404, object{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404, "message": "secrets \"" + parts[5] + "\" not found"})
			return
		}
		data := map[string]string{}
		for k, v := range found {
			data[k] = base64.StdEncoding.EncodeToString([]byte(v))
		}
		say(200, object{"kind": "Secret", "apiVersion": "v1", "metadata": object{"name": parts[5], "namespace": parts[3]}, "data": data})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/tokenreviews"):
		var review struct {
			Spec struct {
				Token string `json:"token"`
			} `json:"spec"`
		}
		_ = json.NewDecoder(r.Body).Decode(&review)
		say(201, object{"kind": "TokenReview", "apiVersion": "authentication.k8s.io/v1", "metadata": object{},
			"status": object{"authenticated": true, "user": object{"username": "system:serviceaccount:cert-manager:" + review.Spec.Token}}})
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/configmaps"):
		say(200, object{"kind": "ConfigMapList", "apiVersion": "v1", "metadata": object{"resourceVersion": "1"}, "items": []object{}})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/subjectaccessreviews"):
		var review struct {
			Spec struct {
				User               string `json:"user"`
				ResourceAttributes struct {
					Verb, Group, Resource string
				} `json:"resourceAttributes"`
			} `json:"spec"`
		}
		_ = json.NewDecoder(r.Body).Decode(&review)
		a := review.Spec.ResourceAttributes
		say(201, object{"kind": "SubjectAccessReview", "apiVersion": "authorization.k8s.io/v1", "metadata": object{},
			"status": object{"allowed": review.Spec.User == certManager && a.Verb == "create" && a.Group == Group && a.Resource == Name}})
	default:
		say(404, object{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
	}
}

// ready is a solver of a cluster whose credentials reach a simulated provider.
func ready(t *testing.T, l host.Library, c *cluster) *Solver {
	t.Helper()
	s := New(l, namespace)
	if err := s.Initialize(&rest.Config{Host: c.url}, nil); err != nil {
		t.Fatal(err)
	}
	return s
}

func challenge(provider, key string) *v1alpha1.ChallengeRequest {
	return &v1alpha1.ChallengeRequest{UID: "1", Type: "dns-01", DNSName: zone, Key: key, ResourceNamespace: namespace,
		ResolvedFQDN: prefix + "." + zone + ".", ResolvedZone: zone + ".",
		Config: &apiextensionsv1.JSON{Raw: []byte(`{"provider":"` + provider + `","credentialSecretRef":{"name":"flui-dns-` + provider + `"}}`)}}
}

func simulated(t *testing.T, c *cluster) *fakecloud.Cloud {
	t.Helper()
	cloud := fakecloud.New()
	s := httptest.NewServer(cloud)
	t.Cleanup(func() { s.CloseClientConnections(); s.Close() })
	c.put("flui-dns-fake", map[string]string{"token": fakecloud.Token, "endpoint": s.URL})
	return cloud
}

func values(cloud *fakecloud.Cloud) []string {
	out := []string{}
	for _, o := range cloud.Objects("records") {
		out = append(out, o.Name+" "+o.Props["type"].(string)+" "+o.Props["value"].(string))
	}
	slices.Sort(out)
	return out
}

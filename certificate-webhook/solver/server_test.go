package solver

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cert-manager/cert-manager/pkg/acme/webhook/apis/acme/v1alpha1"
	"github.com/cert-manager/cert-manager/pkg/acme/webhook/cmd/server"
	"github.com/cert-manager/cert-manager/pkg/issuer/acme/dns/webhook"
	"github.com/spf13/pflag"
	"k8s.io/client-go/rest"

	"github.com/flui-cloud/infra/contract"
)

const certManager = "system:serviceaccount:cert-manager:cert-manager"

// TestServedToCertManager runs the whole server beside a stand-in for the
// Kubernetes API and calls it with the client of cert-manager itself.
func TestServedToCertManager(t *testing.T) {
	c := newCluster(t)
	cloud := simulated(t, c)
	folder := t.TempDir()
	kubeconfig := filepath.Join(folder, "config")
	must(t, os.WriteFile(kubeconfig, []byte(`{"apiVersion":"v1","kind":"Config","current-context":"x","clusters":[{"name":"x","cluster":{"server":"`+c.url+`"}}],
"users":[{"name":"x","user":{"token":"webhook"}}],"contexts":[{"name":"x","context":{"cluster":"x","user":"x"}}]}`), 0o600))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	address := l.Addr().String()
	_, port, _ := net.SplitHostPort(address)
	must(t, l.Close())

	s := New(modules(t, map[string]*contract.ConnectionField{"fake": nil}), namespace)
	ctx, stop := context.WithCancel(t.Context())
	// Not through its command, which can set up logging only once in a process.
	options := server.NewWebhookServerOptions(Group, s)
	flags := pflag.NewFlagSet("webhook", pflag.ContinueOnError)
	options.RecommendedOptions.AddFlags(flags)
	must(t, flags.Parse([]string{"--secure-port=" + port, "--bind-address=127.0.0.1", "--cert-dir=" + folder, "--kubeconfig=" + kubeconfig,
		"--authentication-kubeconfig=" + kubeconfig, "--authorization-kubeconfig=" + kubeconfig, "--authentication-tolerate-lookup-failure"}))
	ended := make(chan error, 1)
	go func() { ended <- options.RunWebhookServer(ctx) }()
	t.Cleanup(func() { stop(); <-ended })

	as := func(who string) *webhook.Webhook {
		w := &webhook.Webhook{}
		must(t, w.Initialize(&rest.Config{Host: "https://" + address, BearerToken: who, TLSClientConfig: rest.TLSClientConfig{Insecure: true}}, nil))
		return w
	}
	issued := func(key string) *v1alpha1.ChallengeRequest {
		ch := challenge("fake", key)
		ch.Config.Raw = []byte(`{"groupName":"` + Group + `","solverName":"` + Name + `","config":` + string(ch.Config.Raw) + `}`)
		return ch
	}
	probe := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	for _, path := range []string{"/livez", "/readyz"} {
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			res, err := probe.Get("https://" + address + path)
			if err == nil {
				_ = res.Body.Close()
				if res.StatusCode == 200 {
					break
				}
			}
			if time.Now().After(end) {
				t.Fatalf("%s never answered well: %v", path, err)
			}
		}
	}

	for _, who := range []string{"", "default"} {
		if err := as(who).Present(issued(first)); err == nil {
			t.Fatalf("%q was let in", who)
		}
	}
	if cloud.Writes() != 0 {
		t.Fatal("a stranger wrote to the domain")
	}
	must(t, as("cert-manager").Present(issued(first)))
	must(t, as("cert-manager").Present(issued(second)))
	must(t, as("cert-manager").CleanUp(issued(first)))
	same(t, values(cloud), prefix+" TXT "+second)
	if err := as("cert-manager").Present(issued("")); err == nil || !strings.Contains(err.Error(), "no valid key") {
		t.Fatalf("cert-manager was told %v", err)
	}
	for _, one := range c.requests() {
		if !slices.Contains([]string{
			"GET /api/v1/namespaces/cert-manager/secrets/flui-dns-fake",
			"GET /api/v1/namespaces/kube-system/configmaps",
			"GET /api/v1/namespaces/kube-system/configmaps/extension-apiserver-authentication",
			"POST /apis/authentication.k8s.io/v1/tokenreviews",
			"POST /apis/authorization.k8s.io/v1/subjectaccessreviews",
		}, one) {
			t.Errorf("the component asked for %s, which its roles do not allow", one)
		}
	}
}

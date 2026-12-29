package conformance

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/protocol"
)

// signingIn starts the module against a cloud whose sign-in is the given one.
func signingIn(t *testing.T, signIn func(real http.Handler) http.HandlerFunc) (*Process, *protocol.Connection) {
	cloud := fakeopenstack.New()
	own := signIn(cloud)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/auth/tokens") {
			own(w, r)
			return
		}
		cloud.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	m, err := Start(build(t, "flui-provider-ovh", hurried))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Kill)
	return m, &protocol.Connection{ID: "c", Secrets: map[string]string{"password": fakeopenstack.Password},
		Settings: map[string]string{"username": fakeopenstack.Username, "authUrl": server.URL + "/v3"}}
}

// TestOVHSharesASignIn gives up on the call that started a sign-in while
// another one waits for it.
func TestOVHSharesASignIn(t *testing.T) {
	t.Parallel()
	m, c := signingIn(t, func(real http.Handler) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { time.Sleep(400 * time.Millisecond); real.ServeHTTP(w, r) }
	})
	go func() { _, _ = m.Call("servers.list", c, contract.ListParams{}, nil, 200*time.Millisecond) }()
	time.Sleep(100 * time.Millisecond)
	if _, err := m.Call("servers.list", c, contract.ListParams{}, nil, 10*time.Second); err != nil {
		t.Fatal(err)
	}
}

// TestOVHSignInWithoutAUser answers a sign-in that names nobody: every call
// says so, and none waits for the one before.
func TestOVHSignInWithoutAUser(t *testing.T) {
	t.Parallel()
	m, c := signingIn(t, func(http.Handler) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Subject-Token", "token-1")
			saying(201, "application/json", `{"token":{"catalog":[]}}`)(w, nil)
		}
	})
	for range 2 {
		if _, err := m.Call("servers.list", c, contract.ListParams{}, nil, 3*time.Second); !protocol.Is(err, protocol.Unavailable) {
			t.Fatalf("%v", err)
		}
	}
}

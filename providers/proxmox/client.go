package proxmox

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const maxAnswer = 32 << 20

// account is one Proxmox VE, a single computer or a cluster of them.
type account struct {
	base, auth string
	web        *http.Client
	// What a person chose, or nothing.
	storage, images, bridge string
	pool                    *pool
}

var (
	tokenName = regexp.MustCompile(`^[^\s@!=]+@[^\s@!=]+![A-Za-z][A-Za-z0-9._-]+$`)
	digits    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func open(c *protocol.Connection) (account, error) {
	set := func(key string) string { return strings.TrimSpace(c.Settings[key]) }
	a := account{storage: set("storage"), images: set("images"), bridge: set("bridge")}
	address, secret := strings.TrimRight(set("address"), "/"), strings.TrimSpace(c.Secrets["token"])
	if !rest.Private(address) {
		return a, protocol.Invalid("address", "The address of Proxmox has to start with https://, for example https://pve.example.com:8006.")
	}
	if u, err := url.Parse(address); err != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return a, protocol.Invalid("address", "The address of Proxmox is only https://, the name and the port, for example https://pve.example.com:8006.")
	}
	id := set("tokenId")
	if !tokenName.MatchString(id) {
		return a, protocol.Invalid("tokenId", "The token ID is written user@realm!name, for example flui@pve!flui.")
	}
	if secret == "" {
		return a, protocol.Errorf(protocol.InvalidCredentials, "The connection needs the secret of the API token.")
	}
	print := strings.ToLower(strings.ReplaceAll(set("fingerprint"), ":", ""))
	if print != "" && !digits.MatchString(print) {
		return a, protocol.Invalid("fingerprint", "The fingerprint is the SHA-256 one: 32 pairs of digits separated by colons.")
	}
	var err error
	if a.pool, err = poolOf(set("addresses"), set("gateway"), set("dns")); err != nil {
		return a, err
	}
	a.base, a.auth, a.web = address+"/api2/json", "PVEAPIToken="+id+"="+secret, webFor(print)
	return a, nil
}

var (
	webs     = map[string]*http.Client{}
	guarding sync.Mutex
)

// webFor is the client for a certificate: the usual one, or one that accepts a
// single certificate and no other.
func webFor(print string) *http.Client {
	if print == "" {
		return rest.Web
	}
	guarding.Lock()
	defer guarding.Unlock()
	if webs[print] == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			// Proxmox signs its certificate itself. The check below takes the
			// place of the usual one, and is stricter.
			InsecureSkipVerify: true, //NOSONAR
			VerifyConnection: func(s tls.ConnectionState) error {
				if got := printOf(s.PeerCertificates[0]); subtle.ConstantTimeCompare([]byte(got), []byte(print)) != 1 {
					return unknownCertificate{got}
				}
				return nil
			},
		}
		webs[print] = &http.Client{Timeout: rest.Web.Timeout, CheckRedirect: rest.Web.CheckRedirect, Transport: t}
	}
	return webs[print]
}

// unknownCertificate is one that nobody vouches for.
type unknownCertificate struct{ print string }

func (unknownCertificate) Error() string { return "unknown certificate" }

func printOf(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return hex.EncodeToString(sum[:])
}

func colons(print string) string {
	pairs := []string{}
	for i := 0; i+2 <= len(print); i += 2 {
		pairs = append(pairs, strings.ToUpper(print[i:i+2]))
	}
	return strings.Join(pairs, ":")
}

func unreached(err error) error {
	var other unknownCertificate
	var refused *tls.CertificateVerificationError
	switch {
	case errors.As(err, &other):
		return protocol.Invalid("fingerprint", "This Proxmox shows another certificate than the one of the connection. Its fingerprint is %s. If it is the one in Proxmox under the node → System → Certificates → pve-ssl.pem, put it in the connection.", colons(other.print))
	case errors.As(err, &refused) && len(refused.UnverifiedCertificates) > 0:
		return protocol.Invalid("fingerprint", "The certificate of this Proxmox could not be trusted: %s. Its fingerprint is %s. If it is the one in Proxmox under the node → System → Certificates → pve-ssl.pem, put it in the connection.", wrong(refused.Err), colons(printOf(refused.UnverifiedCertificates[0])))
	}
	return rest.Unreached(err)
}

func wrong(err error) string {
	var name x509.HostnameError
	var invalid x509.CertificateInvalidError
	var unknown x509.UnknownAuthorityError
	switch {
	case errors.As(err, &name):
		return "it is for another name than the one in the address"
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return "it has expired"
	case errors.As(err, &unknown):
		return "it is not signed by a known authority"
	}
	return "it is not valid"
}

// get reads, post, put and drop change. Every one is sent a single time.
func (a account) get(ctx context.Context, path string, query url.Values, out any) error {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return a.send(ctx, http.MethodGet, path, nil, out)
}

// change asks for something that goes on after the answer. It answers the task
// that does it.
func (a account) change(ctx context.Context, method, path string, form url.Values) (string, error) {
	var task *string
	if method == http.MethodDelete && len(form) > 0 {
		path, form = path+"?"+form.Encode(), nil
	}
	if err := a.send(ctx, method, path, form, &task); err != nil || task == nil {
		return "", err
	}
	return *task, nil
}

func (a account) send(ctx context.Context, method, path string, form url.Values, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", a.auth)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := a.web.Do(r)
	if err != nil {
		return unreached(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return rest.Unreached(err)
	}
	var said struct {
		Data    json.RawMessage `json:"data"`
		Message string          `json:"message"`
		Errors  map[string]any  `json:"errors"`
	}
	odd := json.Unmarshal(raw, &said) != nil
	if res.StatusCode != http.StatusOK {
		return refusal(res, said.Message, said.Errors)
	}
	if odd || len(said.Data) == 0 {
		return protocol.Errorf(protocol.Unavailable, "Something that is not Proxmox answered at this address.")
	}
	if json.Unmarshal(said.Data, out) != nil {
		return protocol.Errorf(protocol.Unavailable, "Proxmox answered in a way this module cannot read.")
	}
	return nil
}

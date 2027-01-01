package openstack

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"sync"

	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

const inTheClear = "This cloud answers without encryption (http). Flui sends the credential only over https."

// atOnce is how many connections to a cloud are kept: a region is read with many
// calls at the same time, and each new one costs a handshake.
const atOnce = 16

var (
	webs     = map[string]*http.Client{}
	guarding sync.Mutex
)

// webFor is the client for a cloud: one that trusts the usual authorities, and
// the one of the person when the cloud has its own.
func webFor(authority string) (*http.Client, error) {
	guarding.Lock()
	defer guarding.Unlock()
	if webs[authority] == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.MaxIdleConnsPerHost = atOnce
		if authority != "" {
			roots, err := x509.SystemCertPool()
			if err != nil {
				roots = x509.NewCertPool()
			}
			if !roots.AppendCertsFromPEM([]byte(authority)) {
				return nil, protocol.Invalid("certificate", "This is not a certificate. It starts with -----BEGIN CERTIFICATE-----.")
			}
			t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
		}
		webs[authority] = &http.Client{Timeout: rest.Web.Timeout, CheckRedirect: rest.Web.CheckRedirect, Transport: careful{t}}
	}
	return webs[authority], nil
}

// careful keeps the credential off the addresses of the catalogue that are not
// encrypted, and says what is wrong with a certificate.
type careful struct{ web http.RoundTripper }

func (c careful) RoundTrip(r *http.Request) (*http.Response, error) {
	if !rest.Private(r.URL.String()) {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, protocol.Invalid("credentials", "%s", inTheClear)
	}
	res, err := c.web.RoundTrip(r)
	var refused *tls.CertificateVerificationError
	if errors.As(err, &refused) {
		return nil, protocol.Invalid("certificate", "%s", wrong(refused.Err))
	}
	return res, err
}

func wrong(err error) string {
	var name x509.HostnameError
	var invalid x509.CertificateInvalidError
	switch {
	case errors.As(err, &name):
		return "The certificate of this cloud is for another name than the one in its address. Ask whoever runs the cloud."
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return "The certificate of this cloud has expired. Ask whoever runs the cloud."
	}
	return "The certificate of this cloud is signed by an authority Flui does not know. Paste the certificate of that authority in CA certificate."
}

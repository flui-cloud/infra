package solver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/cert-manager/cert-manager/pkg/acme/webhook/apis/acme/v1alpha1"
)

const prefix = "_acme-challenge"

var (
	domainName = regexp.MustCompile(`^([a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	secretName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	proof      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}={0,2}$`)
)

// config is the block an issuer gives this solver.
type config struct {
	Provider   string `json:"provider"`
	Credential struct {
		Name string `json:"name"`
	} `json:"credentialSecretRef"`
}

// record is the one value a challenge is about.
type record struct{ zone, name, value string }

func readConfig(ch *v1alpha1.ChallengeRequest) (config, error) {
	var c config
	if ch.Config == nil {
		return c, errors.New("the solver has no config: it needs provider and credentialSecretRef")
	}
	d := json.NewDecoder(bytes.NewReader(ch.Config.Raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return c, fmt.Errorf("the config of the solver could not be read: %w", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return c, errors.New("the config of the solver holds more than one value")
	}
	if !secretName.MatchString(c.Credential.Name) {
		return c, errors.New("credentialSecretRef.name has to name a Secret")
	}
	return c, nil
}

// readRecord refuses every name outside of _acme-challenge, whatever the
// credential could write.
func readRecord(ch *v1alpha1.ChallengeRequest) (record, error) {
	full, zone := plain(ch.ResolvedFQDN), plain(ch.ResolvedZone)
	switch {
	case ch.Type != "dns-01":
		return record{}, fmt.Errorf("%.40q is not a challenge this solver answers", ch.Type)
	case !domainName.MatchString(full) || !domainName.MatchString(zone) || len(full) > 253:
		return record{}, errors.New("the challenge does not name a domain")
	case !strings.HasPrefix(full, prefix+"."):
		return record{}, fmt.Errorf("%s is not a name under %s and is left alone", full, prefix)
	case !proof.MatchString(ch.Key):
		return record{}, errors.New("the challenge holds no valid key")
	case full == zone:
		return record{zone, "@", ch.Key}, nil
	}
	name, inside := strings.CutSuffix(full, "."+zone)
	if !inside {
		return record{}, fmt.Errorf("%s is not a name of %s", full, zone)
	}
	return record{zone, name, ch.Key}, nil
}

func plain(name string) string { return strings.ToLower(strings.TrimSuffix(name, ".")) }

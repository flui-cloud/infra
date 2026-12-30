package proxmox

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

var (
	lacking        = regexp.MustCompile(`Permission check failed \(([^,()]+), ([^()]+)\)`)
	missing        = regexp.MustCompile(`(?i)does not exist|no such (vm|task|node)`)
	busy           = regexp.MustCompile(`(?i)can't lock file|(vm|ct) is locked|got lock request timeout|no quorum|detected modified configuration|checksum mismatch`)
	taken          = regexp.MustCompile(`(?i)already exists|file exists`)
	unheard        = regexp.MustCompile(`(?i)powerdown failed`)
	fetchedAlready = regexp.MustCompile(`(?i)refusing to override existing file`)
)

// refusal reads an answer that is not a good one. Proxmox often says why only
// beside the number of the status.
func refusal(res *http.Response, message string, wrong map[string]any) error {
	said := strings.TrimSpace(message)
	if said == "" {
		_, said, _ = strings.Cut(res.Status, " ")
	}
	for _, field := range slices.Sorted(maps.Keys(wrong)) {
		said += " " + field + ": " + strings.TrimSpace(fmt.Sprint(wrong[field]))
	}
	return meant(res.StatusCode, rest.Short(strings.TrimSpace(said))).From(fmt.Sprint(res.StatusCode), rest.Short(said))
}

func meant(status int, said string) *protocol.Error {
	switch {
	case status == http.StatusUnauthorized:
		return protocol.Errorf(protocol.InvalidCredentials, "Proxmox refused the API token. Check its ID and its secret, and that it has not expired.")
	case status == http.StatusForbidden:
		e := protocol.Errorf(protocol.PermissionDenied, "The API token may not do this in Proxmox.")
		if m := lacking.FindStringSubmatch(said); m != nil {
			e.Message = fmt.Sprintf("The API token may not do this in Proxmox: it needs %s on %s.", m[2], m[1])
			e.Permission = m[2]
		}
		return e
	case status == http.StatusTooManyRequests:
		return protocol.Errorf(protocol.RateLimited, "Too many calls to Proxmox.")
	case status >= 595 && status <= 599:
		return protocol.Errorf(protocol.Unavailable, "One of the computers of this Proxmox does not answer.")
	case status == http.StatusBadGateway, status == http.StatusServiceUnavailable, status == http.StatusGatewayTimeout, status < 400:
		return protocol.Errorf(protocol.Unavailable, "Proxmox is not available right now.")
	case status == http.StatusNotImplemented:
		return protocol.Errorf(protocol.NotSupported, "This version of Proxmox VE is too old. Flui needs %s or later.", oldest)
	case status == http.StatusNotFound, missing.MatchString(said):
		return protocol.Errorf(protocol.NotFound, "Proxmox does not have it: %s", said)
	case said == "" || said == http.StatusText(status) && status >= 500:
		return protocol.Errorf(protocol.Unavailable, "Proxmox failed without saying why.")
	}
	return protocol.Errorf(protocol.InvalidRequest, "Proxmox refused: %s", said)
}

// says is whether Proxmox gave this reason.
func says(err error, reason *regexp.Regexp) bool {
	var e *protocol.Error
	return errors.As(err, &e) && e.Provider != nil && reason.MatchString(e.Provider.Message)
}

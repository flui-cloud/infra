package module

import (
	"strings"

	"github.com/flui-cloud/infra/contract"
)

// SameKey compares the key itself: what follows it is a comment.
func SameKey(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	return len(x) > 1 && len(y) > 1 && x[0] == y[0] && x[1] == y[1]
}

// Signed writes on a key that Flui made it, for the providers that keep no
// labels on keys: what follows a key is free text.
func Signed(publicKey string, l contract.Labels) string {
	for _, name := range []string{contract.LabelManagedBy, contract.LabelInstallation} {
		if v := l[name]; v != "" && !strings.ContainsAny(v, " \t\r\n") {
			publicKey = strings.TrimSpace(publicKey) + " " + name + "=" + v
		}
	}
	return publicKey
}

// Signs reads back what Signed wrote.
func Signs(publicKey string) contract.Labels {
	out := contract.Labels{}
	for i, word := range strings.Fields(publicKey) {
		if name, v, ok := strings.Cut(word, "="); i > 1 && ok && (name == contract.LabelManagedBy || name == contract.LabelInstallation) {
			out[name] = v
		}
	}
	return out
}

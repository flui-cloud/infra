package proxmox

import (
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

// Proxmox has no labels. What Flui has to know of a server is in one line of
// its notes, which a person can add to, and a tag tells the servers with such a
// line from all the others.
const (
	tag      = "flui"
	maxNotes = 8192
	above    = "Made by Flui, which knows this server by the next line. Notes can be added below.\n\n"
)

var line = regexp.MustCompile(`(?m)^flui: ([A-Za-z0-9_-]+)\s*$`)

// mark is what that line holds.
type mark struct {
	// ID tells two servers that had the same number one after the other.
	ID string `json:"id"`
	// Number is the number it was made with. A copy somebody makes of a server has
	// the same notes and another number, and is not Flui's.
	Number  int             `json:"number"`
	Name    string          `json:"name"`
	Labels  contract.Labels `json:"labels"`
	Volumes []disk          `json:"volumes,omitempty"`
}

// disk is a volume. Its place in the list is its number on the server.
type disk struct {
	Role   string          `json:"role"`
	Name   string          `json:"name"`
	Labels contract.Labels `json:"labels,omitempty"`
}

func (m mark) notes() (string, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	out := above + "flui: " + base64.RawURLEncoding.EncodeToString(raw)
	if over := len(out) - maxNotes; over > 0 {
		return "", protocol.Invalid("labels", "The labels are too long for Proxmox by %d characters.", over*3/4+1)
	}
	return out, nil
}

// server is a virtual machine that Flui made.
type server struct {
	thing
	mark
	config config
}

func marked(c config) (mark, bool) {
	var m mark
	found := line.FindStringSubmatch(string(c["description"]))
	if found == nil {
		return m, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(found[1])
	return m, err == nil && json.Unmarshal(raw, &m) == nil && m.ID != ""
}

func (s server) id() string { return strconv.Itoa(s.Number) + ":" + s.ID }

func (s server) ref() contract.Ref { return contract.Ref{ID: s.id(), Location: s.Node} }

func (s server) carries(want contract.Labels) bool { return module.Has(s.Labels, want) }

func (s server) resource() *contract.Resource {
	out := &contract.Resource{Ref: s.ref(), Type: contract.TypeServer, Role: s.Labels[contract.LabelRole], Key: s.Labels[contract.LabelKey], Name: s.Name}
	if at := made(s.config); at != nil {
		out.CreatedAt = *at
	}
	return out
}

// numbered reads an id of this module: the number of the server and its mark.
func numbered(id, what string) (int, string, error) {
	number, rest, _ := strings.Cut(id, ":")
	n, err := strconv.Atoi(number)
	if err != nil || rest == "" {
		return 0, "", protocol.Errorf(protocol.NotFound, "Proxmox has no such %s.", what)
	}
	return n, rest, nil
}

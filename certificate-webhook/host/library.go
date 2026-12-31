// Package host starts the provider modules the way Flui does: one JSON message
// per line, with nothing secret in the arguments or in the environment.
package host

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

var providerID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// needed is what a module has to offer to answer a challenge.
var needed = []string{"dns.records", "dns.create", "dns.delete"}

// Module is one program of the image.
type Module struct {
	ID     string
	Fields []contract.ConnectionField
	path   string
}

// Library is the closed list of modules, read once from the image. A name from
// outside is only ever looked up in it and never becomes part of a path.
type Library struct{ modules map[string]Module }

// Open reads <folder>/<provider>/<version>/, as scripts/bundle-modules.sh lays
// it out.
func Open(folder string) (Library, error) {
	l := Library{map[string]Module{}}
	files, err := filepath.Glob(filepath.Join(folder, "*", "*", "descriptor.json"))
	if err != nil {
		return l, err
	}
	for _, file := range files {
		m, err := read(file)
		if err != nil {
			return l, fmt.Errorf("%s: %w", file, err)
		}
		if _, twice := l.modules[m.ID]; twice {
			return l, fmt.Errorf("%s holds more than one version of %s", folder, m.ID)
		}
		l.modules[m.ID] = m
	}
	if len(l.modules) == 0 {
		return l, fmt.Errorf("%s holds no provider module", folder)
	}
	return l, nil
}

func read(file string) (Module, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return Module{}, err
	}
	var d contract.Descriptor
	if err := json.Unmarshal(raw, &d); err != nil {
		return Module{}, err
	}
	home := filepath.Dir(file)
	m := Module{ID: d.ID, Fields: d.Connection.Fields, path: filepath.Join(home, "flui-provider-"+d.ID)}
	switch {
	case !providerID.MatchString(d.ID) || filepath.Base(filepath.Dir(home)) != d.ID:
		return Module{}, fmt.Errorf("this is not the folder of %q", d.ID)
	case d.Contract != protocol.Version:
		return Module{}, fmt.Errorf("the module speaks contract %s instead of %s", d.Contract, protocol.Version)
	}
	for _, method := range needed {
		if !slices.Contains(d.Methods, method) {
			return Module{}, fmt.Errorf("the module does not offer %s", method)
		}
	}
	if info, err := os.Lstat(m.path); err != nil {
		return Module{}, err
	} else if !info.Mode().IsRegular() {
		return Module{}, fmt.Errorf("%s is not a program", m.path)
	}
	return m, nil
}

// Find answers a module of the list and nothing else.
func (l Library) Find(provider string) (Module, error) {
	m, ok := l.modules[provider]
	if !ok {
		return m, fmt.Errorf("the provider %.40q is not one of those here: %s", provider, strings.Join(l.Providers(), ", "))
	}
	return m, nil
}

func (l Library) Providers() []string { return slices.Sorted(maps.Keys(l.modules)) }

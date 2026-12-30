package fakeproxmox

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Proxmox publishes what every call takes and answers, and has no library for
// Go. The simulator keeps to that description, both ways: a module that asks for
// something else is refused here before a real Proxmox would.
//
//go:embed schema.json
var saved []byte

// asked are the calls the module makes.
var asked = []string{
	"GET /version", "GET /access/permissions", "GET /cluster/resources", "GET /cluster/nextid",
	"GET /nodes/{node}/certificates/info", "GET /nodes/{node}/storage", "GET /nodes/{node}/network",
	"GET /nodes/{node}/storage/{storage}/content", "POST /nodes/{node}/storage/{storage}/download-url",
	"GET /nodes/{node}/tasks", "GET /nodes/{node}/tasks/{upid}/status",
	"POST /nodes/{node}/qemu", "GET /nodes/{node}/qemu/{vmid}/config", "POST /nodes/{node}/qemu/{vmid}/config",
	"PUT /nodes/{node}/qemu/{vmid}/resize", "DELETE /nodes/{node}/qemu/{vmid}", "GET /nodes/{node}/qemu/{vmid}/status/current",
	"POST /nodes/{node}/qemu/{vmid}/status/start", "POST /nodes/{node}/qemu/{vmid}/status/stop",
	"POST /nodes/{node}/qemu/{vmid}/status/shutdown", "POST /nodes/{node}/qemu/{vmid}/status/reboot", "POST /nodes/{node}/qemu/{vmid}/status/reset",
}

// shape is one value in the description, or many.
type shape struct {
	Type      string      `json:"type,omitempty"`
	Optional  flag        `json:"optional,omitempty"`
	Enum      []string    `json:"enum,omitempty"`
	Pattern   string      `json:"pattern,omitempty"`
	MaxLength json.Number `json:"maxLength,omitempty"`
	Minimum   json.Number `json:"minimum,omitempty"`
	Default   flag        `json:"default_key,omitempty"`
	Alias     string      `json:"alias,omitempty"`
	// KeyAlias is the option whose value the name itself is: virtio=<address>.
	KeyAlias   string           `json:"keyAlias,omitempty"`
	Format     json.RawMessage  `json:"format,omitempty"`
	Items      *shape           `json:"items,omitempty"`
	Properties map[string]shape `json:"properties,omitempty"`
}

type flag bool

func (f *flag) UnmarshalJSON(raw []byte) error {
	*f = flag(bytes.Equal(raw, []byte("1")) || bytes.Equal(raw, []byte("true")) || bytes.Equal(raw, []byte(`"1"`)))
	return nil
}

type call struct {
	Parameters shape `json:"parameters"`
	Returns    shape `json:"returns"`
}

type schema map[string]call

// Trim takes from the description Proxmox publishes what the module uses, with
// no text in it.
func Trim(raw []byte) ([]byte, error) {
	s, err := readSchema(raw)
	if err != nil {
		return nil, err
	}
	lines := []string{}
	for _, name := range slices.Sorted(maps.Keys(s)) {
		c := s[name]
		c.Parameters.slim()
		c.Returns.slim()
		one, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		lines = append(lines, strconv.Quote(name)+": "+string(one))
	}
	return []byte("{\n" + strings.Join(lines, ",\n") + "\n}\n"), nil
}

func (s *shape) slim() {
	if options := s.options(); options != nil {
		for k, o := range options {
			o.slim()
			options[k] = o
		}
		s.Format, _ = json.Marshal(options)
	}
	if s.Items != nil {
		s.Items.slim()
	}
	for k, p := range s.Properties {
		p.slim()
		s.Properties[k] = p
	}
}

func readSchema(raw []byte) (schema, error) {
	if s := (schema{}); json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	type branch struct {
		Path     string          `json:"path"`
		Info     map[string]call `json:"info"`
		Children json.RawMessage `json:"children"`
	}
	at := bytes.IndexByte(raw, '[')
	if at < 0 {
		return nil, fmt.Errorf("this is not the description of Proxmox")
	}
	out := schema{}
	var walk func(raw []byte) error
	walk = func(raw []byte) error {
		var all []branch
		if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&all); err != nil {
			return err
		}
		for _, b := range all {
			for method, c := range b.Info {
				if name := method + " " + b.Path; slices.Contains(asked, name) {
					out[name] = c
				}
			}
			if len(b.Children) > 0 {
				if err := walk(b.Children); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(raw[at:]); err != nil {
		return nil, err
	}
	for _, name := range asked {
		if _, there := out[name]; !there {
			return nil, fmt.Errorf("Proxmox no longer has the call %s", name)
		}
	}
	return out, nil
}

// described is the saved description, or a newer one to try the module with.
func described() schema {
	raw := saved
	if path := os.Getenv("PROXMOX_API"); path != "" {
		var err error
		if raw, err = os.ReadFile(path); err != nil {
			panic(err)
		}
	}
	s, err := readSchema(raw)
	if err != nil {
		panic(err)
	}
	return s
}

// options are the pieces of a value written "a=1,b=2".
func (s shape) options() map[string]shape {
	var out map[string]shape
	if len(s.Format) == 0 || json.Unmarshal(s.Format, &out) != nil {
		return nil
	}
	return out
}

var numbered = regexp.MustCompile(`^([a-z]+)\d+$`)

func (s shape) named(name string) (shape, bool) {
	if p, there := s.Properties[name]; there {
		return p, true
	}
	if m := numbered.FindStringSubmatch(name); m != nil {
		p, there := s.Properties[m[1]+"[n]"]
		return p, there
	}
	return shape{}, false
}

// takes says what is wrong with the values sent, by name.
func (c call) takes(sent url.Values) map[string]string {
	wrong := map[string]string{}
	for name, values := range sent {
		p, there := c.Parameters.named(name)
		if !there {
			wrong[name] = "property is not defined in schema and the schema does not allow additional properties"
		} else if why := p.refuses(values[0]); why != "" {
			wrong[name] = why
		}
	}
	for name, p := range c.Parameters.Properties {
		if !bool(p.Optional) && !strings.HasSuffix(name, "[n]") && !sent.Has(name) {
			wrong[name] = "property is missing and it is not optional"
		}
	}
	return wrong
}

func (s shape) refuses(value string) string {
	n, notNumber := strconv.ParseFloat(value, 64)
	switch s.Type {
	case "integer":
		if notNumber != nil || n != math.Trunc(n) {
			return "type check ('integer') failed - got '" + value + "'"
		}
	case "number":
		if notNumber != nil {
			return "type check ('number') failed - got '" + value + "'"
		}
	case "boolean":
		if !slices.Contains([]string{"0", "1", "true", "false"}, value) {
			return "type check ('boolean') failed - got '" + value + "'"
		}
	}
	if least, err := s.Minimum.Float64(); err == nil && notNumber == nil && n < least {
		return "value must have a minimum value of " + s.Minimum.String()
	}
	if len(s.Enum) > 0 && !slices.Contains(s.Enum, value) {
		return "value '" + value + "' does not have a value in the enumeration '" + strings.Join(s.Enum, ", ") + "'"
	}
	if most, err := s.MaxLength.Int64(); err == nil && len(value) > int(most) {
		return "value may only be " + s.MaxLength.String() + " characters long"
	}
	if p, err := regexp.Compile(`^(?:` + s.Pattern + `)$`); err == nil && s.Pattern != "" && !p.MatchString(value) {
		return "value does not match the regex pattern"
	}
	if options := s.options(); options != nil {
		return pieces(options, value)
	}
	return ""
}

func pieces(options map[string]shape, value string) string {
	seen := map[string]bool{}
	for _, piece := range strings.Split(value, ",") {
		name, given, found := strings.Cut(piece, "=")
		if !found {
			given = piece
			for k, o := range options {
				if o.Default {
					name = k
				}
			}
		}
		o, there := options[name]
		if there && o.Alias != "" {
			if o.KeyAlias != "" {
				seen[o.KeyAlias] = true
			}
			name = o.Alias
			o = options[name]
		}
		if !there || seen[name] {
			return "invalid format - format error " + name + ": property is not defined in schema"
		}
		if seen[name] = true; o.refuses(given) != "" {
			return "invalid format - " + name + ": " + o.refuses(given)
		}
	}
	for name, o := range options {
		if !bool(o.Optional) && o.Alias == "" && !seen[name] {
			return "invalid format - " + name + ": property is missing and it is not optional"
		}
	}
	return ""
}

// strays says where an answer of the simulator is not one of Proxmox.
func (s shape) strays(at string, value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case []any:
		if s.Type != "array" || s.Items == nil {
			return at + " is no list"
		}
		for _, one := range v {
			if why := s.Items.strays(at+"[]", one); why != "" {
				return why
			}
		}
	case map[string]any:
		if len(s.Properties) == 0 {
			return ""
		}
		for name, one := range v {
			p, there := s.named(name)
			if !there {
				return at + " has no " + name
			}
			if why := p.strays(at+"."+name, one); why != "" {
				return why
			}
		}
		for name, p := range s.Properties {
			if _, there := v[name]; !there && !bool(p.Optional) && !strings.HasSuffix(name, "[n]") {
				return at + " lacks " + name
			}
		}
	default:
		if why := s.refuses(fmt.Sprint(v)); why != "" {
			return at + ": " + why
		}
	}
	return ""
}

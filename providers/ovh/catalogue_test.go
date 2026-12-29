package ovh

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
)

type schema map[string]struct {
	Properties map[string]struct {
		Type     string `json:"type"`
		FullType string `json:"fullType"`
	} `json:"properties"`
}

// kinds are the Go kinds that can hold a type of OVHcloud's schema.
var kinds = map[string][]reflect.Kind{
	"string": {reflect.String}, "boolean": {reflect.Bool},
	"long": {reflect.Int, reflect.Int64, reflect.Float64}, "double": {reflect.Float64},
}

// TestPriceListKeepsToItsSchema reads the price list only through fields
// OVHcloud publishes. PRICE_LIST_SCHEMA names a newer copy of the schema.
func TestPriceListKeepsToItsSchema(t *testing.T) {
	path := os.Getenv("PRICE_LIST_SCHEMA")
	if path == "" {
		path = "testdata/price-list-schema.json"
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var published struct {
		APIs []struct {
			Path       string `json:"path"`
			Operations []struct {
				Method string `json:"httpMethod"`
				Answer string `json:"responseType"`
			} `json:"operations"`
		} `json:"apis"`
		Models schema
	}
	if err := json.Unmarshal(raw, &published); err != nil {
		t.Fatal(err)
	}
	const models = "order.catalog.public."
	answers := ""
	for _, a := range published.APIs {
		for _, o := range a.Operations {
			if o.Method == http.MethodGet && strings.HasSuffix(priceList, a.Path) {
				answers = o.Answer
			}
		}
	}
	if answers != models+"Catalog" {
		t.Errorf("the price list answers %q", answers)
	}
	published.Models.check(t, models+"Catalog", reflect.TypeFor[listing]())
	published.Models.check(t, models+"Plan", reflect.TypeFor[addon]())
}

func (s schema) check(t *testing.T, model string, as reflect.Type) {
	for f := range as.Fields() {
		name := f.Tag.Get("json")
		p, there := s[model].Properties[name]
		if !there {
			t.Errorf("%s has no %q", model, name)
			continue
		}
		want := p.FullType
		if want == "" {
			want = p.Type
		}
		s.fits(t, model+"."+name, want, f.Type)
	}
}

func (s schema) fits(t *testing.T, at, want string, as reflect.Type) {
	if as == reflect.TypeFor[json.RawMessage]() {
		return
	}
	one, many := strings.CutSuffix(want, "[]")
	if many != (as.Kind() == reflect.Slice) {
		t.Errorf("%s is %s and is read as %s", at, want, as)
		return
	}
	if many {
		s.fits(t, at, one, as.Elem())
		return
	}
	if as.Kind() == reflect.Struct {
		s.check(t, one, as)
		return
	}
	allowed := kinds[one]
	switch number := one == "long" || one == "double"; {
	case strings.HasSuffix(one, "Enum"):
		allowed = kinds["string"]
	case number && as == reflect.TypeFor[json.Number]():
		return
	}
	if as == reflect.TypeFor[json.Number]() {
		allowed = nil
	}
	for _, k := range allowed {
		if as.Kind() == k {
			return
		}
	}
	t.Errorf("%s is %s and is read as %s", at, want, as)
}

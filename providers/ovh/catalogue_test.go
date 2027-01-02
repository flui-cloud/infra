package ovh

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"slices"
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

type published struct {
	APIs []struct {
		Path       string `json:"path"`
		Operations []struct {
			Method string `json:"httpMethod"`
			Answer string `json:"responseType"`
			Status struct {
				Value string `json:"value"`
			} `json:"apiStatus"`
			Parameters []struct {
				Name, DataType, ParamType string
			} `json:"parameters"`
		} `json:"operations"`
	} `json:"apis"`
	Models schema
}

// publishedIn is the schema kept with the tests, or the newer copy a variable
// names.
func publishedIn(t *testing.T, variable, kept string) published {
	path := os.Getenv(variable)
	if path == "" {
		path = "testdata/" + kept
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out published
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestDomainsKeepToTheirSchema writes records only through the calls and the
// fields OVHcloud publishes. DOMAIN_SCHEMA names a newer copy of the schema.
func TestDomainsKeepToTheirSchema(t *testing.T) {
	published := publishedIn(t, "DOMAIN_SCHEMA", "domain-schema.json")
	const models, record = "domain.zone.", "/domain/zone/{zoneName}/record"
	calls := map[string]string{}
	for _, a := range published.APIs {
		for _, o := range a.Operations {
			takes := []string{}
			for _, p := range o.Parameters {
				if p.ParamType != "path" {
					takes = append(takes, strings.TrimSpace(p.Name+" "+p.DataType))
				}
			}
			slices.Sort(takes)
			calls[o.Method+" "+a.Path] = strings.Join(takes, ", ") + " > " + o.Answer + " " + o.Status.Value
		}
	}
	for call, want := range map[string]string{
		"GET " + record: "fieldType " + models + "RecordTypeEnum, subDomain string > long[] PRODUCTION", "POST " + record: models + "RecordCreate > " + models + "Record PRODUCTION",
		"GET " + record + "/{id}": " > " + models + "Record PRODUCTION", "PUT " + record + "/{id}": models + "RecordUpdate > void PRODUCTION",
		"DELETE " + record + "/{id}": " > void PRODUCTION", "POST /domain/zone/{zoneName}/refresh": " > void PRODUCTION",
	} {
		if calls[call] != want {
			t.Errorf("%s is now %q", call, calls[call])
		}
	}
	if zones := calls["GET /domain/zone"]; !strings.HasSuffix(zones, "> string[] PRODUCTION") {
		t.Errorf("the domains are now %q", zones)
	}
	published.Models.check(t, models+"Record", reflect.TypeFor[zoneRecord]())
	published.Models.check(t, models+"RecordCreate", reflect.TypeFor[newRecord]())
	published.Models.check(t, models+"RecordUpdate", reflect.TypeFor[changedRecord]())
}

// TestPriceListKeepsToItsSchema reads the price list only through fields
// OVHcloud publishes. PRICE_LIST_SCHEMA names a newer copy of the schema.
func TestPriceListKeepsToItsSchema(t *testing.T) {
	published := publishedIn(t, "PRICE_LIST_SCHEMA", "price-list-schema.json")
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

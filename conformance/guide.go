package conformance

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/flui-cloud/infra/contract"
)

var onlyGo = regexp.MustCompile(`\(\?[^:]|\[\[:|\\[AzQECapP]`)

// guides checks that a person who follows the guide ends up with every value
// the connection needs, and that its examples pass its own checks.
func (s Subject) guides(t *testing.T, form contract.ConnectionForm) {
	g := form.Guide
	if g == nil {
		return
	}
	known, asked := map[string]bool{}, []string{}
	for _, f := range form.Fields {
		known[f.Key] = true
	}
	for _, step := range g.Steps {
		if step.Title == "" || step.Why == "" || len(step.Do) == 0 {
			t.Errorf("the step %q is not complete", step.Title)
		}
		for _, do := range step.Do {
			linked(t, do.Link)
			if strings.Count(do.Text, "**")%2 != 0 {
				t.Errorf("%q marks half a word", do.Text)
			}
		}
		if step.Shows != nil && len(step.Shows.Rows) == 0 {
			t.Errorf("the drawing of %q is empty", step.Title)
		}
		asked = append(asked, step.Fields...)
	}
	for _, f := range form.Fields {
		if n := len(slices.DeleteFunc(slices.Clone(asked), func(key string) bool { return key != f.Key })); n != 1 {
			t.Errorf("the guide asks %d times for %s", n, f.Key)
		}
	}
	for _, key := range asked {
		if !known[key] {
			t.Errorf("the guide asks for %s, which the connection does not have", key)
		}
	}
	for key, check := range g.Checks {
		if !known[key] {
			t.Errorf("the guide checks %s, which the connection does not have", key)
		}
		portable(t, check.Pattern)
		if check.Example != "" && !fits(check, check.Example) {
			t.Errorf("the example of %s does not pass its own check", key)
		}
		for _, m := range check.Mistakes {
			portable(t, m.Pattern)
		}
	}
	commanded(t, form)
}

// placeless holds for the guides Flui shows as they are: it writes its address
// only where the key of the account or of the domains is made.
func placeless(t *testing.T, form contract.ConnectionForm) {
	if form.Guide == nil {
		return
	}
	for _, step := range form.Guide.Steps {
		for _, do := range step.Do {
			if strings.Contains(do.Text, "{address}") {
				t.Errorf("nobody writes the address in %q", do.Text)
			}
		}
	}
}

func commanded(t *testing.T, form contract.ConnectionForm) {
	c := form.Guide.Command
	if c == nil {
		return
	}
	linked(t, c.Open)
	for key, pattern := range c.Finds {
		portable(t, pattern)
		found := regexp.MustCompile(pattern).FindStringSubmatch(c.Prints)
		if len(found) != 2 {
			t.Errorf("%s is not in what the command prints", key)
			continue
		}
		if !fits(form.Guide.Checks[key], found[1]) {
			t.Errorf("%s, as the command prints it, does not pass its check", key)
		}
	}
}

func fits(c contract.GuideCheck, value string) bool {
	if c.Pattern != "" {
		return regexp.MustCompile(c.Pattern).MatchString(value)
	}
	return !slices.ContainsFunc(c.Mistakes, func(m contract.GuideMistake) bool { return regexp.MustCompile(m.Pattern).MatchString(value) })
}

// portable keeps a pattern to what Go and a browser read the same way.
func portable(t *testing.T, pattern string) {
	t.Helper()
	if _, err := regexp.Compile(pattern); err != nil {
		t.Fatal(err)
	}
	if onlyGo.MatchString(pattern) || len(pattern) > 300 {
		t.Fatalf("a browser does not read the pattern %s", pattern)
	}
}

func linked(t *testing.T, l *contract.GuideLink) {
	if l != nil && (l.Label == "" || !strings.HasPrefix(l.URL, "https://")) {
		t.Errorf("%+v is not a link", *l)
	}
}

var aField = regexp.MustCompile(`\{(\w+)\}`)

// stored checks that Flui can offer the storage without asking the provider.
func stored(t *testing.T, r contract.ObjectStorageRule) {
	if r.Provisioning == "key_required" {
		if r.Connection == nil {
			t.Fatal("the storage needs a key and does not say which")
		}
		pair := 0
		for _, f := range r.Connection.Fields {
			switch {
			case f.Key == "accessKey" && f.Required && !f.Secret, f.Key == "secretKey" && f.Required && f.Secret:
				pair++
			case f.Secret:
				t.Errorf("%s is secret: beside the key only what goes in an address is kept", f.Key)
			}
		}
		if pair != 2 {
			t.Error("the key of the storage is asked as accessKey and secretKey")
		}
	}
	if r.SettlesIn < 0 || r.SettlesIn > 600 {
		t.Errorf("a person would wait %d seconds for the key to work", r.SettlesIn)
	}
	if len(r.Locations) == 0 {
		return
	}
	if !slices.ContainsFunc(r.Locations, func(l contract.StorageLocation) bool { return l.ID == r.DefaultLocation }) {
		t.Errorf("%q is not a location of the storage", r.DefaultLocation)
	}
	for _, l := range r.Locations {
		if l.Name == "" || !strings.HasPrefix(l.Endpoint, "https://") {
			t.Errorf("incomplete location: %+v", l)
		}
		for _, field := range aField.FindAllStringSubmatch(l.Endpoint, -1) {
			if r.Connection == nil || !slices.ContainsFunc(r.Connection.Fields, func(f contract.ConnectionField) bool { return f.Key == field[1] }) {
				t.Errorf("the address of %s names %s, which the connection does not have", l.ID, field[1])
			}
		}
		if _, err := strconv.ParseFloat(l.PerGbMonth, 64); r.Price != nil && err != nil {
			t.Errorf("%s has no price", l.ID)
		}
	}
}

// answers checks that a person can connect the models, knowing where their
// questions go and what they cost.
func answers(t *testing.T, r contract.ModelsRule) {
	if r.Name == "" || r.AnswersFrom == "" {
		t.Errorf("incomplete models: %+v", r)
	}
	for _, address := range []string{r.Endpoint, r.Pricing} {
		if !strings.HasPrefix(address, "https://") {
			t.Errorf("%q is not an address", address)
		}
	}
	if f := r.Connection.Fields; len(f) != 1 || f[0].Key != "apiKey" || !f[0].Secret || !f[0].Required {
		t.Error("the key of the models is asked as one secret, apiKey")
	}
	if r.Connection.Guide == nil {
		t.Error("nothing says how to make the key of the models")
	}
}

// named checks that the module opens a key made for domains as it opens the one
// of the account, or that it can be told from it.
func named(t *testing.T, account contract.ConnectionForm, r contract.DNSRules) {
	for _, f := range r.Connection.Fields {
		if r.KeyRequired {
			if f.SavedAs != "" || slices.ContainsFunc(account.Fields, func(a contract.ConnectionField) bool { return a.Key == f.Key }) {
				t.Errorf("%s would be taken for a field of the account", f.Key)
			}
			continue
		}
		if !slices.ContainsFunc(account.Fields, func(a contract.ConnectionField) bool {
			return a.Key == f.Key && a.Secret == f.Secret && a.SavedAs == f.SavedAs
		}) {
			t.Errorf("%s is not a field of the account", f.Key)
		}
	}
	if r.Connection.Guide == nil || r.SettlesIn < 0 || r.SettlesIn > 600 {
		t.Error("nothing says how to make the key for domains, or how long it takes to work")
	}
}

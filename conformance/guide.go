package conformance

import (
	"regexp"
	"slices"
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

package environment

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The operator docs of the environment (docs/environment.md) say what the pages say of themselves: every word the docs name in bold and every sentence they quote is shown by
// the Environment form, its plan and run sections, or the Image sub-page. A page that renames a button or rewrites a line turns this red until the docs follow.
func TestTheEnvironmentDocsUseThePagesOwnWords(t *testing.T) {
	doc := readFile(t, "../../../docs/environment.md")
	var pages strings.Builder
	for _, f := range []string{"templates/environment.html", "templates/plan.html", "plan.go", "../image/image.html"} { // plan.go words a run's differences
		pages.WriteString(readFile(t, f))
	}
	all := pages.String()
	bold := regexp.MustCompile(`\*\*([^*]+)\*\*`).FindAllStringSubmatch(doc, -1)
	if len(bold) < 25 {
		t.Fatalf("docs/environment.md names only %d buttons, fields and headings in bold", len(bold))
	}
	for _, m := range bold {
		if w := strings.Join(strings.Fields(m[1]), " "); !strings.Contains(all, w) {
			t.Errorf("docs/environment.md names **%s**, which no page shows", w)
		}
	}
	quoted := regexp.MustCompile(`"([A-Z][^"]{20,})"`).FindAllStringSubmatch(doc, -1)
	if len(quoted) < 3 {
		t.Fatalf("docs/environment.md quotes only %d of the pages' lines", len(quoted))
	}
	for _, m := range quoted {
		if !strings.Contains(all, strings.Join(strings.Fields(m[1]), " ")) {
			t.Errorf("docs/environment.md quotes %q, which no page says", m[1])
		}
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

package integrations

import (
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The operator docs (docs/integrations.md) and the Setup page's Integrations box say what each Integrations page says of itself: each page's first line, quoted, and the
// buttons and fields the docs name in bold are words the pages show. A page that renames a button or rewrites its first line turns this red until the docs follow.
func TestTheOperatorDocsAndTheSetupBoxUseThePagesOwnWords(t *testing.T) {
	doc := read(t, "../../../docs/integrations.md")
	overview := read(t, "../setup/templates/setup.html")
	pages := map[string]string{"providers.html": "Model providers", "codehosts.html": "Code hosts", "skillsources.html": "Skill sources", "toolservers.html": "Tool servers",
		"credentials.html": "Credentials"}
	var all strings.Builder
	for file, title := range pages {
		b, err := fs.ReadFile(tplFS, "templates/"+file)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(b)
		m := regexp.MustCompile(`<h1>` + regexp.QuoteMeta(title) + `</h1>.*?\n<p class="mu">([^<]*?\.)(?: |<|$)`).FindSubmatch(b)
		if m == nil {
			t.Errorf("%s: no first line under <h1>%s</h1>", file, title)
			continue
		}
		first := string(m[1])
		if !strings.Contains(doc, `"`+first+`"`) {
			t.Errorf("docs/integrations.md does not quote the first line of %s: %q", title, first)
		}
		if !strings.Contains(overview, `<div class="b">`+title+`</div><div class="xs mu">`+first+`</div>`) {
			t.Errorf("the Setup page's Integrations box does not say %s's first line: %q", title, first)
		}
	}
	for _, dir := range []string{"../setup/templates/", "../environment/templates/"} { // the Environment form picks what the Integrations pages register
		tpl, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range tpl {
			all.WriteString(read(t, dir+e.Name()))
		}
	}
	bold := regexp.MustCompile(`\*\*([^*]+)\*\*`).FindAllStringSubmatch(doc, -1)
	if len(bold) < 20 {
		t.Fatalf("docs/integrations.md names only %d buttons and fields in bold", len(bold))
	}
	for _, m := range bold {
		if !strings.Contains(all.String(), m[1]) {
			t.Errorf("docs/integrations.md names **%s**, which no page shows", m[1])
		}
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

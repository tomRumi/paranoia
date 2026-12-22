package environment

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// UX pass 2026-11-23, should-fix 10: each row of At a glance is one flex row, pill then text then link, and the CSS keeps it on one line (the text takes the width left, wraps within itself).
func TestAtAGlanceRowsAreOneRowEach(t *testing.T) {
	s := newSite(t)
	_, page, _ := s.do(t, "owner", "GET", "/projects/demo/container", nil)
	box := page[strings.Index(page, `id="env-summary"`):strings.Index(page, `id="env-form"`)]
	rows := regexp.MustCompile(`(?s)<li[^>]*>.*?</li>`).FindAllString(box, -1)
	if len(rows) == 0 {
		t.Fatalf("no rows:\n%s", box)
	}
	for _, r := range rows {
		if !regexp.MustCompile(`^<li class="list-group-item d-flex[^"]*gap-row"[^>]*><span class="badge text-bg-[a-z]+ spill [a-z]+">[a-z]+</span> <span class="gap-text">.*?</span>( <a class="link[^"]*" href="[^"]+">[^<]+</a>)?</li>$`).MatchString(r) {
			t.Errorf("not pill, text, link in one row: %s", r)
		}
	}
	css, err := os.ReadFile("../../static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`\.gap-row\{[^}]*flex-wrap:nowrap`).Match(css) || !regexp.MustCompile(`\.gap-text\{[^}]*flex:1 1 0[^}]*min-width:0`).Match(css) {
		t.Errorf("the stylesheet does not keep a row on one line")
	}
}

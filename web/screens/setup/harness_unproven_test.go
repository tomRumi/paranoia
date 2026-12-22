package setup_test

import (
	"context"
	"strings"
	"testing"
)

// Journey 3, step 3.3 (run b): a release built without proof leaves every harness unproven, and the agent's Harness list is empty. The page says why in plain words and where to act,
// instead of an empty list.
func TestAnEmptyHarnessListSaysWhyAndWhatToDo(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	_, page := s.get(boss, "/agents/engineer/config")
	if strings.Contains(page, `id="harness-none"`) {
		t.Fatalf("a proven harness is offered and the page still says there is none")
	}
	if _, err := s.pool.Exec(context.Background(), `UPDATE ao.harness_versions SET contract_ok_at=NULL`); err != nil {
		t.Fatal(err)
	}
	_, page = s.get(boss, "/agents/engineer/config")
	i := strings.Index(page, `id="harness-none"`)
	if i < 0 {
		t.Fatalf("no explanation of the empty Harness list:\n%s", page)
	}
	box := page[i:]
	box = box[:strings.Index(box, "</p>")]
	for _, want := range []string{"No harness has passed its test", "no agent can run", `href="/setup#setup-harnesses"`} {
		if !strings.Contains(box, want) {
			t.Errorf("the explanation lacks %q: %s", want, box)
		}
	}
	if strings.Contains(box, "built without") { // a tree that does not match its proof empties the list too: the page does not claim how the release was made
		t.Errorf("the explanation says how the release was built: %s", box)
	}
}

// Journey 4 (run d, 390 px): the Harness select named each harness with its manifest's auth list, raw JSON cut off at the box edge. An option is plain words: the harness name and version.
func TestTheHarnessOptionIsPlainWords(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if _, err := s.pool.Exec(context.Background(), `UPDATE ao.harness_versions SET manifest = jsonb_set(manifest, '{auth}', '["anthropic_oauth","anthropic_key","bearer"]') WHERE is_current AND contract_ok_at IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	_, page := s.get(boss, "/agents/engineer/config")
	i := strings.Index(page, `id="harness"`)
	if i < 0 {
		t.Fatalf("no Harness select:\n%s", page)
	}
	sel := page[i:]
	sel = sel[:strings.Index(sel, "</select>")]
	if !strings.Contains(sel, "<option") {
		t.Fatalf("no proven harness offered: %s", sel)
	}
	for _, bad := range []string{"[", "]", "&#34;", `"anthropic`, "anthropic_oauth"} {
		if strings.Contains(sel, bad) {
			t.Errorf("a Harness option carries raw JSON (%q): %s", bad, sel)
		}
	}
}

// Journey 4 (run d, 390 px): the permission tables stack at phone width (class stk with a data-label on every cell), so a tool name has the whole line and breaks nowhere; the browser
// fixture ci/acceptance/journeys/test/fixtures/agent-config-perm.html is this markup.
func TestThePermissionTablesStackAtPhoneWidth(t *testing.T) {
	s := newSite(t)
	_, page := s.get(s.client("boss"), "/agents/engineer/config")
	for _, id := range []string{"perm-fields", "perm-actions"} {
		i := strings.Index(page, `id="`+id+`"`)
		if i < 0 {
			t.Fatalf("no %s table:\n%s", id, page)
		}
		tbl := page[strings.LastIndex(page[:i], "<table"):]
		tbl = tbl[:strings.Index(tbl, "</table>")]
		if !strings.Contains(tbl[:strings.Index(tbl, ">")], " stk") {
			t.Errorf("%s does not stack at phone width: %s", id, tbl[:80])
		}
		if td, lab := strings.Count(tbl, "<td"), strings.Count(tbl, "data-label="); td != lab {
			t.Errorf("%s: %d cells, %d carry a data-label", id, td, lab)
		}
	}
}

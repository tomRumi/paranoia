package core

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// The shared list partial: a real table with one header row, a label on every cell (the phone layout reads it), the sort flag only on the columns that sort.
func TestTablePartialDrawsHeaderLabelsAndSortFlags(t *testing.T) {
	tb := Table{Key: "things", ID: "things-t", RowKey: "thing", Empty: "None yet.",
		Columns: []Column{{Key: "name", Label: "Name", Sortable: true}, {Key: "note", Label: "Note"}, {Key: "when", Label: "When", Sortable: true, Class: "r"}},
		Rows:    []Row{{ID: "7", Class: "on", Go: "/things/7", Cells: []Cell{Text("<b>seven</b>"), Text("a note"), {HTML: "3m", Sort: "1700000000"}}}}}
	h := string(TableHTML(tb))
	for _, want := range []string{
		`<table class="table table-hover align-middle dt" data-table="things" id="things-t"><thead><tr>`,
		`<th data-col="name" data-sort aria-sort="none" tabindex="0"`,
		`<th data-col="note" title="Drag to move the column.">Note</th>`,
		`<th data-col="when" data-sort aria-sort="none" tabindex="0" title="Sort by When. Drag to move the column." class="r">When</th>`,
		`<tr class="on" data-thing="7" data-go="/things/7">`,
		`<td data-col="name" data-label="Name">&lt;b&gt;seven&lt;/b&gt;</td>`,
		`<td data-col="note" data-label="Note">a note</td>`,
		`<td data-col="when" data-v="1700000000" class="r" data-label="When">3m</td>`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("the table lacks %s:\n%s", want, h)
		}
	}
	if strings.Count(h, "<thead>") != 1 || strings.Count(h, "<th ") != 3 || strings.Count(h, " data-sort ") != 2 {
		t.Errorf("want one header row of 3 cells, 2 of them sortable:\n%s", h)
	}
	tb.Rows = nil
	if e := string(TableHTML(tb)); !strings.Contains(e, `<tr class="e"><td colspan="3" class="text-body-secondary">None yet.</td></tr>`) || !strings.Contains(e, "<thead>") {
		t.Errorf("an empty list keeps its header and says so in one row:\n%s", e)
	}
}

// The logo files are served from our own origin as svg (the CSP's img-src 'self' allows them), and the shell links the wordmark in its header and the icon as the favicon.
func TestShellShowsTheLogoFromOwnOrigin(t *testing.T) {
	s := New(nil, 0)
	h := s.Handler()
	for _, f := range []string{"paranoia-logo.svg", "paranoia-icon.svg"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/static/"+f, nil))
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/svg+xml" || !strings.HasPrefix(rec.Body.String(), "<svg") {
			t.Errorf("%s: %d %q", f, rec.Code, rec.Header().Get("Content-Type"))
		}
		if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "img-src 'self'") {
			t.Errorf("the CSP does not allow own-origin images: %q", rec.Header().Get("Content-Security-Policy"))
		}
	}
	var b strings.Builder
	if err := s.tpl.ExecuteTemplate(&b, "shell", shellData{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<link rel="icon" href="/static/paranoia-icon.svg" type="image/svg+xml">`, `<img class="ph-logo" id="logo" src="/static/paranoia-logo.svg" alt="Paranoia" height="28"></header>`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the shell lacks %s", want)
		}
	}
}

// The ? button of a page carries its explanation in the popover's attribute, escaped, so a quote or a tag in the words cannot break the page.
func TestHelpIsAPopoverButtonWithEscapedText(t *testing.T) {
	h := string(Help(`Each "agent" <b>runs</b> & stops`))
	for _, want := range []string{`<button type="button"`, `data-bs-toggle="popover"`, `data-bs-trigger="focus"`, `aria-label="What is this?"`, `Each &#34;agent&#34; &lt;b&gt;runs&lt;/b&gt; &amp; stops`} {
		if !strings.Contains(h, want) {
			t.Errorf("the help button lacks %s:\n%s", want, h)
		}
	}
	if strings.Contains(h, "<b>") {
		t.Errorf("a tag in the words reached the page unescaped:\n%s", h)
	}
}

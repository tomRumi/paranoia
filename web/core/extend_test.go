package core

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"log"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func sec(slot string, order int, name string, f Section) SectionDef {
	return SectionDef{Slot: slot, Order: order, Name: name, Draw: f}
}

// captureLog sends the standard logger to a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	var b bytes.Buffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &b
}

// Sections draw in order, whatever the registration order, for the user and key given; one that errors, panics or overruns its time draws one short warning
// with its name (never the raw error) in its place, the failure is logged with slot, name, key and error (and the stack for a panic), and the others still draw.
func TestSectionsDrawInOrderAndAFailureStaysInItsPlace(t *testing.T) {
	logs := captureLog(t)
	defer func(d time.Duration) { SectionTimeout = d }(SectionTimeout)
	SectionTimeout = 50 * time.Millisecond
	s := New(nil, 1)
	s.AddSection(sec(SlotCardSide, 20, "second", func(_ context.Context, u *User, k string) (template.HTML, error) {
		return template.HTML("<b>second " + k + " for " + u.Login + "</b>"), nil
	}))
	s.AddSection(sec(SlotCardSide, 10, "egress log", func(context.Context, *User, string) (template.HTML, error) {
		return "", errors.New("egress log <gone>")
	}))
	s.AddSection(sec(SlotCardSide, 5, "first", func(context.Context, *User, string) (template.HTML, error) { return "<i>first</i>", nil }))
	s.AddSection(sec(SlotCardSide, 30, "cross-check", func(context.Context, *User, string) (template.HTML, error) { panic("boom") }))
	s.AddSection(sec(SlotCardSide, 40, "slow", func(ctx context.Context, _ *User, _ string) (template.HTML, error) {
		<-ctx.Done() // a query that would hang: the section's context ends after SectionTimeout
		return "", ctx.Err()
	}))
	start := time.Now()
	got := string(s.Sections(context.Background(), SlotCardSide, &User{Login: "owner"}, "DEMO-3"))
	if el := time.Since(start); el > time.Second {
		t.Fatalf("a slow section held the page %v", el)
	}
	warn := func(n string) string {
		return `<div class="sm" data-section-error="1"><span class="spill warn">could not load ` + n + `; logged</span></div>`
	}
	want := `<i>first</i>` + warn("egress log") + `<b>second DEMO-3 for owner</b>` + warn("cross-check") + warn("slow")
	if got != want {
		t.Fatalf("sections:\n got %s\nwant %s", got, want)
	}
	l := logs.String()
	for _, w := range []string{`section card/egress log key="DEMO-3": egress log <gone>`, `section card/cross-check key="DEMO-3": panic: boom`, "runtime/debug.Stack", `section card/slow key="DEMO-3": context deadline exceeded`} {
		if !strings.Contains(l, w) {
			t.Errorf("the log lacks %q:\n%s", w, l)
		}
	}
	if s.Sections(context.Background(), SlotRun, nil, "1") != "" {
		t.Fatal("an empty slot draws something")
	}
}

// Fingerprints joins the slot's fingerprints; one that fails reads "!", so the panel redraws into the warning line.
func TestFingerprints(t *testing.T) {
	captureLog(t)
	s := New(nil, 1)
	n := "a"
	s.AddSection(SectionDef{Slot: SlotCardSide, Order: 1, Name: "x", Draw: func(context.Context, *User, string) (template.HTML, error) { return "", nil },
		Fingerprint: func(_ context.Context, k string) (string, error) { return n + k, nil }})
	s.AddSection(sec(SlotCardSide, 2, "nofp", func(context.Context, *User, string) (template.HTML, error) { return "", nil }))
	s.AddSection(SectionDef{Slot: SlotCardSide, Order: 3, Name: "y", Draw: func(context.Context, *User, string) (template.HTML, error) { return "", nil },
		Fingerprint: func(context.Context, string) (string, error) { return "", errors.New("down") }})
	a := s.Fingerprints(context.Background(), SlotCardSide, "K")
	n = "b"
	if b := s.Fingerprints(context.Background(), SlotCardSide, "K"); a != "x=aK;y=!;" || b == a {
		t.Fatalf("fingerprints %q then %q", a, b)
	}
}

// Registration is closed by Handler, and a registration that would collide panics at start: a duplicate (slot, order), a second Live for a key, an unknown slot.
func TestRegistrationPanics(t *testing.T) {
	draw := func(context.Context, *User, string) (template.HTML, error) { return "", nil }
	panics := func(what string, f func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s is accepted", what)
			}
		}()
		f()
	}
	s := New(nil, 1)
	s.AddSection(sec(SlotRun, 10, "egress", draw))
	s.Live("health", "/health")
	panics("a duplicate (slot, order)", func() { s.AddSection(sec(SlotRun, 10, "other", draw)) })
	panics("a second Live for a key", func() { s.Live("health", "/status") })
	panics("an unknown slot", func() { s.AddSection(sec("cardz", 1, "x", draw)) })
	panics("a section without a name", func() { s.AddSection(sec(SlotRun, 11, "", draw)) })
	s.AddSection(sec(SlotCardSide, 10, "same order, other slot", draw))
	s.Handler()
	panics("Live after Handler", func() { s.Live("chat", "/chat") })
	panics("AddSection after Handler", func() { s.AddSection(sec(SlotRun, 20, "late", draw)) })
	panics("Stylesheet after Handler", func() { s.Stylesheet("late", nil) })
}

// The nav: only items a screen made live are shown, each a link, a group header with its first shown item; Live adds one.
func TestLiveNavShowsOnlyWhatHasATarget(t *testing.T) {
	s := New(nil, 1)
	for k, h := range map[string]string{"inbox": "/inbox", "board": "/board", "setup": "/setup", "runs": "/runs"} {
		s.Live(k, h)
	}
	want := []navItem{
		{Group: "Work", Key: "inbox", Label: "Inbox", Icon: "inbox", Href: "/inbox", Live: true, Count: 3},
		{Key: "board", Label: "Board", Icon: "board", Href: "/board", Live: true},
		{Group: "Operate", Key: "runs", Label: "Runs", Icon: "play", Href: "/runs", Live: true},
		{Key: "setup", Label: "Setup", Icon: "bot", Href: "/setup", Live: true, Foot: true}, // the footer item keeps no group
	}
	got := s.nav(3, 0)
	if len(got) != len(want) {
		t.Fatalf("nav %+v, want %+v", got, want)
	}
	for i := range want {
		got[i].Paths = nil // the paths are navOn's table, tested on their own
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("nav[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	page := func(nav []navItem) string {
		var b bytes.Buffer
		if err := s.tpl.ExecuteTemplate(&b, "shell", shellData{Page: Page{Title: "Board"}, NavOn: "board", User: "owner", Nav: nav, InboxCount: 3, Sheets: s.sheets}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	s.Live("health", "/health")
	h := page(s.nav(3, 0))
	if !strings.Contains(h, `<a class="ni" href="/health" data-nav="health"`) || strings.Contains(h, `data-nav="chat"`) || strings.Contains(h, `class="ni off"`) {
		t.Fatalf("Live did not make health a link, or a label without a target is shown:\n%s", h)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("an unknown nav key is accepted")
		}
	}()
	s.Live("helth", "/helth")
}

// The Resources group (design v3 M3 §2.4) shows nothing until one of its pages is live; then its header comes with that item, and its paths are its own.
func TestResourcesNavGroup(t *testing.T) {
	s := New(nil, 1)
	s.Live("board", "/board")
	for _, n := range s.nav(0, 0) {
		if n.Group == "Resources" {
			t.Fatalf("an empty Resources group is shown: %+v", n)
		}
	}
	s.Live("credentials", "/integrations/credentials")
	got := s.nav(0, 0)
	if last := got[len(got)-1]; last.Key != "credentials" || last.Group != "Resources" {
		t.Fatalf("the first live item of the group carries its header: %+v", got)
	}
	for p, want := range map[string]string{"/integrations/providers/claude-max/models": "providers", "/integrations/code-hosts": "code-hosts", "/integrations/skills/local": "skill-sources",
		"/integrations/tools/new": "tool-servers", "/integrations/credentials": "credentials", "/skills/x": "skill-sources", "/providers/x/models": "setup",
		"/settings/limits": "settings", "/settings/deploy": "settings", "/settings": "settings"} {
		if got := navOn(p); got != want {
			t.Errorf("navOn(%s) = %q, want %q", p, got, want)
		}
	}
}

// A screen's stylesheet is served under /static/screens/ and linked after app.css on shell pages; the login page has none.
func TestScreenStylesheet(t *testing.T) {
	s := New(nil, 1)
	s.Stylesheet("workflows", []byte(".wf-canvas{display:block}"))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/static/screens/workflows.css", nil))
	if rec.Code != 200 || rec.Body.String() != ".wf-canvas{display:block}" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("served %d %q %s", rec.Code, rec.Body.String(), rec.Header().Get("Content-Type"))
	}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/static/screens/chat.css", nil))
	if rec.Code != 404 {
		t.Fatal("an unregistered sheet answers", rec.Code)
	}
	var b bytes.Buffer
	s.tpl.ExecuteTemplate(&b, "shell", shellData{User: "owner", Nav: s.nav(0, 0), Sheets: s.sheets})
	if !strings.Contains(b.String(), `<link rel="stylesheet" href="/static/app.css"><link rel="stylesheet" href="/static/screens/workflows.css"></head>`) {
		t.Fatalf("the sheet is not linked:\n%.400s", b.String())
	}
	b.Reset()
	s.tpl.ExecuteTemplate(&b, "login.html", map[string]any{"Title": "Sign in"})
	if !strings.Contains(b.String(), `href="/static/app.css"></head>`) {
		t.Fatalf("the login head changed:\n%.400s", b.String())
	}
}

// LiveOwner: the owner's own item (Credentials) is left out of a member's sidebar, and the group header moves to the next item of its group or goes.
func TestLiveOwnerHidesTheItemFromAMember(t *testing.T) {
	s := New(nil, 1)
	s.Live("board", "/board")
	s.LiveOwner("credentials", "/integrations/credentials")
	keys := func(ns []navItem) (out []string) {
		for _, n := range ns {
			out = append(out, n.Group+":"+n.Key)
		}
		return
	}
	if got := keys(s.navFor(&User{Role: "owner"}, 0, 0)); len(got) != 2 || got[1] != "Resources:credentials" {
		t.Fatalf("the owner's sidebar: %v", got)
	}
	if got := keys(s.navFor(&User{Role: "member"}, 0, 0)); len(got) != 1 || got[0] != "Work:board" {
		t.Fatalf("a member's sidebar: %v", got)
	}
	s.Live("tool-servers", "/integrations/tools")
	if got := keys(s.navFor(&User{Role: "member"}, 0, 0)); len(got) != 2 || got[1] != "Resources:tool-servers" {
		t.Fatalf("the header moves to the group's next item: %v", got)
	}
}

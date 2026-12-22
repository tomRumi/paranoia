package work

import (
	"html/template"
	"os"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/blockfix"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

func uxRender(t *testing.T, name string, data any) string {
	t.Helper()
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))
	return string(w.render(name, data))
}

// the <li> of one setup step
func stepLi(t *testing.T, page, key string) string {
	t.Helper()
	i := strings.Index(page, `data-step="`+key+`"`)
	if i < 0 {
		t.Fatalf("no step %s:\n%s", key, page)
	}
	j := strings.Index(page[i:], "</li>")
	return page[i : i+j]
}

// UX pass 2026-11-23, should-fix 1: the setup list has an action. Each step that is not done is a button to its page; the first open one is the primary button, the rest are plain buttons;
// a done step stays a quiet link.
func TestTheSetupListHasAButtonPerOpenStepAndOnePrimary(t *testing.T) {
	items := []store.SetupItem{
		{Key: "provider", Label: "Connect a model provider", Href: "/integrations/providers", Done: true, Counted: "Counted 1: claude-max (checked ok)."},
		{Key: "code-host", Label: "Connect a code host", Href: "/integrations/code-hosts", Counted: "Counted none."},
		{Key: "skills", Label: "Add a skill source", Href: "/integrations/skills", Counted: "Counted none.", Optional: true},
	}
	page := uxRender(t, "setup_next", map[string]any{"Items": items, "Projects": nil, "First": "code-host"})
	open := stepLi(t, page, "code-host")
	if !regexp.MustCompile(`<a class="btn btn-primary"[^>]*href="/integrations/code-hosts"[^>]*>Connect a code host</a>`).MatchString(open) {
		t.Errorf("the first open step is not the primary button:\n%s", open)
	}
	opt := stepLi(t, page, "skills")
	if !regexp.MustCompile(`<a class="btn btn-outline-secondary"[^>]*href="/integrations/skills"[^>]*>Add a skill source</a>`).MatchString(opt) {
		t.Errorf("a later open step is not a plain button:\n%s", opt)
	}
	done := stepLi(t, page, "provider")
	if strings.Contains(done, `class="btn`) {
		t.Errorf("a done step is a button:\n%s", done)
	}
	if strings.Count(page, `class="btn btn-primary"`) != 1 {
		t.Errorf("there must be exactly one primary action:\n%s", page)
	}
}

// should-fix 11 and 12: a blocked card shows why in the banner slot at the top of the page, not in the 165 px Properties column; the Properties column only points to it. The banner carries the
// reason, the fix link and the Re-run button, and gives the owner a line of their own when the text is the agent's.
func TestABlockedCardSaysWhyAtTheTopInTheOwnersWords(t *testing.T) {
	vm := cardPage{Key: "JR-2", Slug: "jr1", Blocked: true, BlockedText: "The agent could not finish: run what the acceptance names in your shell, wait a few seconds and submit again",
		FixHref: "/projects/jr1/environment/plan", FixText: "Open what each run gets", Cmd: "c1", Attempts: 1, Env: &envVM{Name: "e"},
		Runs: []runVM{{ID: 9, Agent: "engineer"}}}
	page := uxRender(t, "card_page", &vm)
	banner := strings.Index(page, `id="blocked-text"`)
	aside := strings.Index(page, `id="card-panel"`)
	if banner < 0 || aside < 0 || banner > aside {
		t.Fatalf("the blocked reason is not above the page body (banner %d, panel %d):\n%s", banner, aside, page)
	}
	if strings.Contains(page[aside:], `id="blocked-text"`) || strings.Contains(page[aside:], `id="rerun"`) {
		t.Errorf("the Properties column still holds the reason or the Re-run button")
	}
	top := page[:aside]
	for _, want := range []string{`id="blocked-banner"`, `role="alert"`, `id="blocked-fix"`, `href="/projects/jr1/environment/plan"`, `id="rerun"`, `action="/cards/JR-2/rerun"`} {
		if !strings.Contains(top, want) {
			t.Errorf("the banner lacks %s", want)
		}
	}
	i := strings.Index(top, `id="blocked-owner"`)
	if i < 0 {
		t.Fatalf("no line for the owner:\n%s", top)
	}
	line := top[i : i+strings.Index(top[i:], "</span>")]
	for _, want := range []string{"engineer", "R-9", `href="/runs/9"`, "Re-run"} {
		if !strings.Contains(line, want) {
			t.Errorf("the owner's line lacks %q: %s", want, line)
		}
	}
	// the agent's own text is labelled as what the agent was told, so the owner is not given two instructions addressed to "you" (UX review of PR #77)
	if l, b := strings.Index(top, `id="blocked-agent-said"`), strings.Index(top, `id="blocked-text"`); l < 0 || l > b || !strings.Contains(top[l:b], "What the agent was told") {
		t.Errorf("the agent's text is not labelled as the agent's (label %d, text %d)", l, b)
	}
	// the panel points to the banner, live or not
	p := uxRender(t, "card_panel", &vm)
	if !strings.Contains(p, `href="/card/JR-2#blocked-banner"`) {
		t.Errorf("the Properties column does not point to the banner:\n%s", p)
	}
	// a block that is not the agent's words has no such line
	vm.BlockedText = "The egress proxy is down."
	if strings.Contains(uxRender(t, "card_page", &vm), `id="blocked-owner"`) {
		t.Errorf("an infrastructure block carries a line about the agent")
	}
	if strings.Contains(uxRender(t, "card_page", &vm), `id="blocked-agent-said"`) {
		t.Errorf("an infrastructure block is labelled as the agent's words")
	}
}

// should-fix 13: a project with no card at all offers one, in the Backlog; a board with cards does not.
func TestAnEmptyBoardOffersANewCard(t *testing.T) {
	col := colVM{Key: "backlog", Name: "Backlog", Slug: "jr1", Icon: "backlog", Backlog: true, BoardEmpty: true}
	page := uxRender(t, "col", &col)
	if !regexp.MustCompile(`No cards yet\.\s*<button class="btn[^"]*"[^>]*hx-get="/cards/new\?project=jr1"[^>]*>New card</button>`).MatchString(page) {
		t.Errorf("an empty board offers no first action:\n%s", page)
	}
	col.BoardEmpty = false
	if strings.Contains(uxRender(t, "col", &col), "New card") {
		t.Errorf("a board with cards still says it has none")
	}
}

// should-fix 13 (390 px): an empty Backlog keeps its header above its two lanes, like a filled one, instead of one row with the header floating beside them.
func TestAnEmptyBacklogKeepsItsColumnOnAPhone(t *testing.T) {
	css, err := os.ReadFile("../../static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`\.bcol:not\(:has\(\.cd\)\):has\(\.backlog-scroll\)\{[^}]*flex-direction:column`).Match(css) {
		t.Errorf("no rule keeps an empty Backlog a column")
	}
}

// A card blocked because its run lacks a program sends the owner to the Image page's recipe first, and says plainly that a Re-run on the same image meets the same gap; Re-run stays,
// and once the image has changed the card no longer warns. The Inbox item says the same, with the link as its primary button.
func TestABlockOnAMissingProgramPointsToTheImageAndWarnsAboutAReRun(t *testing.T) {
	const href = "/projects/jr1/environment/image#image-advanced"
	vm := cardPage{Key: "JR-2", Slug: "jr1", Blocked: true, BlockedText: "The run's environment lacks pytest, which the agent needs: no pip, offline.",
		FixHref: href, FixText: "Build the image from a recipe", ImageNote: blockfix.SameImageNote(false), Cmd: "c1", Attempts: 1, Env: &envVM{Name: "e"}, Runs: []runVM{{ID: 9, Agent: "engineer"}}}
	page := uxRender(t, "card_page", &vm)
	fix, note, rerun := strings.Index(page, `id="blocked-fix" href="`+href), strings.Index(page, `id="blocked-image-note"`), strings.Index(page, `id="rerun"`)
	if fix < 0 || note < fix || rerun < note {
		t.Fatalf("the Image link comes first, then the warning, and Re-run stays (fix %d, note %d, rerun %d):\n%s", fix, note, rerun, page)
	}
	if !strings.Contains(page, "same image") {
		t.Errorf("no plain warning")
	}
	vm.ImageNote = blockfix.SameImageNote(true) // the image changed since the run
	if p := uxRender(t, "card_page", &vm); strings.Contains(p, `id="blocked-image-note"`) || !strings.Contains(p, `id="rerun"`) || !strings.Contains(p, `id="blocked-fix"`) {
		t.Errorf("after an image change the warning is gone, the link and Re-run stay:\n%s", p)
	}
	in := uxRender(t, "inbox_page", &inboxVM{Item: &inboxItem{ID: 9, Kind: "failure", Title: "JR-2 is blocked", Card: "JR-2", Project: "jr1", CanRerun: true, Cmd: "inbox9", FixHref: href, FixText: "Build the image from a recipe", ImageNote: blockfix.SameImageNote(false)}})
	f, n, r := strings.Index(in, `id="notice-fix" href="`+href), strings.Index(in, `id="notice-image-note"`), strings.Index(in, `id="rerun"`)
	if f < 0 || n < f || r < n {
		t.Errorf("the Inbox item: link, then warning, then Re-run (%d %d %d):\n%s", f, n, r, in)
	}
}

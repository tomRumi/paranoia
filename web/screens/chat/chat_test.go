package chat

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pkgchat "agent_orchestrator/pkg/chat"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/runs"
)

// shot writes a page of fragments with the app's stylesheets to $V1_SHOTS/<name>.html, to look at against the mockup (nothing is written without the variable).
func shot(t *testing.T, name, body string) {
	dir := os.Getenv("V1_SHOTS")
	if dir == "" {
		return
	}
	static, _ := filepath.Abs("../../static/app.css")
	own, _ := filepath.Abs("chat.css")
	page := `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="file://` + static + `"><link rel="stylesheet" href="file://` + own + `"></head><body style="height:100vh;display:flex;flex-direction:column">` + body + `</body></html>`
	if err := os.WriteFile(filepath.Join(dir, name+".html"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The thread page: the owner's message on the right, the answer in paragraphs with the link to its run (log and tool calls), a turn at work polled, a turn lost at a restart said in
// words, the composer with a fresh send key, and the "N cards await deputy check" count with Check all.
func TestTheThreadDrawsAnswersRunsAndTheSendKey(t *testing.T) {
	tpl := Templates()
	ms := Msgs([]pkgchat.Message{
		{ID: 1, Role: "user", Body: "Check the CI and tell me what is red.", RunID: 7},
		{ID: 2, Role: "agent", Body: "The last run-all on 4f2c1 is green: 41 items, none red.\n\nI noted it in my notebook with the date.", RunID: 7},
		{ID: 3, Role: "user", Body: "Triage the Backlog of demo-site.", RunID: 9},
		{ID: 4, Role: "system", Body: "Not answered: the app restarted before this turn ended. Send it again.", RunID: 9},
		{ID: 5, Role: "user", Body: "And check DEMO-12 again.", RunID: 11, Pending: true},
	})
	vm := ThreadVM{Agent: "deputy-owner", ChatID: 5, Model: "claude-opus-5-5 on anthropic-max", Key: "k-123", Msgs: ms, Pending: true, Awaiting: 2, CanCheckAll: true}
	p := Page(tpl, vm)
	body, act := string(p.Body), string(p.Actions)
	for _, want := range []string{`class="mu-b">Check the CI`, `<p>The last run-all on 4f2c1 is green`, `<p>I noted it`, `href="/runs/7"`, "Not answered: the app restarted", `href="/runs/9"`,
		`hx-get="/chat/deputy-owner/5/thread" hx-trigger="every 2s"`, `name="key" value="k-123"`, `hx-post="/chat/deputy-owner/5"`, "is working on it"} {
		if !strings.Contains(body, want) {
			t.Errorf("the thread lacks %s", want)
		}
	}
	if !strings.Contains(act, "2 cards await deputy check") || !strings.Contains(act, `action="/deputy/check-all"`) {
		t.Errorf("actions: %s", act)
	}
	idle := string(Page(tpl, ThreadVM{Agent: "deputy-owner", ChatID: 5, Key: "k"}).Body)
	if strings.Contains(idle, "hx-trigger") || !strings.Contains(idle, "No messages yet") {
		t.Errorf("an idle thread polls or lacks the empty line:\n%s", idle)
	}
	shot(t, "chat-deputy-owner", `<header class="hd" style="display:flex;gap:8px;padding:8px 16px;align-items:center"><b>Chat / deputy-owner</b><span class="grow"></span>`+act+`</header><div class="main" style="flex:1;min-height:0;display:flex">`+body+`</div>`)
}

// An agent writes Markdown, so its answer is drawn as headings, lists and tables, a card's key as a link to the card, and what it writes as HTML stays words. The user's own message is
// drawn as typed (the marks showed in every answer).
func TestAnAgentsAnswerIsFormatted(t *testing.T) {
	answer := "I filed **PAR-121**, see [the card](PAR-121).\n\n- one\n- two\n\n| # | Status |\n|---|---|\n| 1 | Met |\n\n<b onclick=x>no tag</b>"
	body := string(Page(Templates(), ThreadVM{Agent: "deputy-owner", ChatID: 5, Key: "k", Msgs: Msgs([]pkgchat.Message{
		{ID: 1, Role: "user", Body: "Is **this** one line?", RunID: 7}, {ID: 2, Role: "agent", Body: answer, RunID: 7}})}).Body)
	for _, want := range []string{"<strong>PAR-121</strong>", `<a href="/card/PAR-121">the card</a>`, "<li>one</li>", "<td>Met</td>", "&lt;b onclick=x&gt;no tag", `class="mu-b">Is **this** one line?`} {
		if !strings.Contains(body, want) {
			t.Errorf("the thread lacks %q", want)
		}
	}
	if strings.Contains(body, "**PAR-121**") || strings.Contains(body, "<b onclick") {
		t.Errorf("the answer shows its marks, or its HTML is a tag:\n%s", body)
	}
}

// The card's "Deputy-owner check" block: the verdict as a pill with the summary, the evidence a line each (no newline in the HTML: the side panel is sent on one line) and the run;
// with unattended checks off, a Done card says so and offers Check now to the owner only. The board badge names the verdict.
func TestTheCheckBlockAndTheBadge(t *testing.T) {
	c := &C{tpl: Templates()}
	pass := string(c.render("check", Decorate(CheckVM{Key: "DEMO-12", Done: true, Started: true, Verdict: "fail", Summary: "The contact page still shows the old number.", Evidence: "opened https://site.example/contact\nscreenshot outbox/browser/contact.png", RunID: 44, RunStatus: "ok", Recorded: "2026-11-12 10:41"})))
	for _, want := range []string{`class="badge spill bad"`, `data-verdict="fail"`, "still shows the old number", "contact<br>screenshot", `href="/runs/44"`} {
		if !strings.Contains(pass, want) {
			t.Errorf("the check block lacks %s:\n%s", want, pass)
		}
	}
	if strings.Contains(pass, "\n") || strings.Contains(pass, "check-now") {
		t.Errorf("a recorded check has a newline or a Check now:\n%s", pass)
	}
	off := Decorate(CheckVM{Key: "DEMO-13", Done: true})
	owner, guest := off, off
	owner.CanAct = true
	if s := string(c.render("check", owner)); !strings.Contains(s, `id="check-off"`) || !strings.Contains(s, `action="/deputy/check/DEMO-13"`) {
		t.Errorf("off, owner:\n%s", s)
	}
	if s := string(c.render("check", guest)); strings.Contains(s, "check-now") {
		t.Errorf("a member is offered Check now:\n%s", s)
	}
	for v, want := range map[string]string{"pass": "DO pass", "fail": "DO fail", "cannot_check": "DO could not check", "": "DO checking"} {
		if Badge(v, false).Text != want {
			t.Errorf("badge %q: %+v", v, Badge(v, false))
		}
	}
	// a board card as the board draws it (web/screens/work/templates/board.html "card"), with the badge as a chip, next to the side block
	b := Badge("pass", false)
	card := `<article class="cd" style="width:280px"><div class="top"><span>DEMO-12</span></div><a class="ti" href="#">Contact page shows the new phone number</a><div class="ds">Done</div><div class="ch"><span class="chip ` + b.Class + `" title="` + template.HTMLEscapeString(b.Title) + `">` + b.Text + `</span></div><div class="ft"><span class="sp"></span><span class="num">2m</span></div></article>`
	shot(t, "card-check", `<div style="display:flex;gap:24px;padding:24px;align-items:flex-start;background:var(--bg)"><div class="bcol" style="width:300px">`+card+`</div><div class="side" style="width:320px">`+pass+string(c.render("check", owner))+`</div></div>`)
}

// B1 fix2 items 1, 2, 5: a claimed pass is "DO checking" on the board and pending on the card, never a pass; a verdict from chat says so on the badge; a card of a project whose check
// slot is empty shows the project's one line and no Check now.
func TestPendingFromChatAndAnEmptySlotAreSaid(t *testing.T) {
	c := &C{tpl: Templates()}
	if b := Badge("", false); b.Text != "DO checking" {
		t.Errorf("a pending claim's badge: %+v", b)
	}
	if b := Badge("fail", true); !strings.Contains(b.Text, "from chat") {
		t.Errorf("a verdict from chat: %+v", b)
	}
	if b := Badge("fail", false); strings.Contains(b.Text, "chat") {
		t.Errorf("a check run's verdict: %+v", b)
	}
	pend := string(c.render("check", Decorate(CheckVM{Key: "DEMO-12", Done: true, Started: true, Claim: "pass", RunID: 44, RunStatus: "ok", CanAct: true})))
	if !strings.Contains(pend, `id="check-pending"`) || strings.Contains(pend, "check-verdict") || strings.Contains(pend, "check-now") {
		t.Errorf("a claimed pass:\n%s", pend)
	}
	off := string(c.render("check", Decorate(CheckVM{Key: "OLD-3", Done: true, CanAct: true, Unattended: true, Off: "Done checks are off for old: it has no environment; give it one on the project's Environment tab"})))
	if !strings.Contains(off, `id="check-env-off"`) || !strings.Contains(off, "Done checks are off for old") || strings.Contains(off, "check-now") {
		t.Errorf("a project with no env:\n%s", off)
	}
	set := string(c.render("settings", SettingVM{On: true, Off: Offs([]string{"old"})}))
	if !strings.Contains(set, "Done checks are off for old: it has no environment; give it one on the project&#39;s Environment tab.") || !strings.Contains(set, `href="/projects/old/settings"`) {
		t.Errorf("the deputy page lacks the project's line:\n%s", set)
	}
	shot(t, "card-check-pending", `<div class="side" style="width:320px;padding:24px">`+pend+off+`</div>`)
}

// The thread page's left column lists every agent one can chat with (read from the database, not a constant); under the open agent it lists its sessions, newest first, each with its
// label and date, the open one marked, and a "New session" button; the composer and the poll belong to the open session. The picker names no single agent in its help.
func TestTheLeftColumnListsTheAgentsAndTheOpenAgentsSessions(t *testing.T) {
	tpl := Templates()
	vm := ThreadVM{Agent: "engineer", ChatID: 8, Model: "claude-opus-5-5 on anthropic-max", Key: "k",
		Agents: []AgentVM{{Name: "architect"}, {Name: "deputy-owner"}, {Name: "engineer", On: true}},
		List:   ListVM{Agent: "engineer", Current: 8, Live: []SessionVM{{ID: 8, Label: "Plan the migration of the billing tables…", Date: "2026-12-12", On: true}, {ID: 3, Label: "New session", Date: "2026-12-10"}}}}
	body := string(Page(tpl, vm).Body)
	for _, want := range []string{`href="/chat/architect"`, `href="/chat/deputy-owner"`, `class="cr on" href="/chat/engineer"`, `href="/chat/engineer/3"`, "Plan the migration of the billing tables…", "2026-12-10",
		`href="/chat/engineer/new"`, `aria-label="Actions for session Plan the migration of the billing tables…"`, `id="end-session"`, "New session", `hx-post="/chat/engineer/8"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the thread page lacks %s:\n%s", want, body)
		}
	}
	if strings.Count(body, `class="cs-l">Plan the migration`) != 1 || strings.Index(body, `/chat/engineer/8"`) > strings.Index(body, `/chat/engineer/3"`) {
		t.Errorf("sessions are listed once, newest first:\n%s", body)
	}
	var b strings.Builder
	tpl.ExecuteTemplate(&b, "pick", PickVM{Agents: []PickAgent{{"architect", "Idle"}, {"engineer", "Idle"}}})
	if s := b.String(); strings.Contains(s, "In v1") || !strings.Contains(s, `href="/chat/engineer"`) || !strings.Contains(s, `id="agent-grid"`) {
		t.Errorf("picker:\n%s", s)
	}
}

// The owner-only refusal is not about one agent.
func TestTheOwnerOnlyRefusalNamesNoSingleAgent(t *testing.T) {
	w := httptest.NewRecorder()
	if ownerOnly(w, &core.User{ID: 8, Role: "member"}) || w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "chats with the deputy-owner") || !strings.Contains(w.Body.String(), "chats with agents") {
		t.Errorf("%d %q", w.Code, w.Body.String())
	}
}

// A turn at work shows what the agent is doing under the owner's message: the lines of its run, drawn by the run page's own line template; once the answer lands the live block is gone and the
// answer keeps its link to the run. Only a pending message with a run is given lines.
func TestAPendingTurnShowsItsLiveLinesAndAnAnsweredOneNone(t *testing.T) {
	tpl := Templates()
	lines := []runs.Line{{Seq: 1, Kind: "a", Text: "Looking at the CI first.", At: "10:00:01 UTC"}, {Seq: 2, Kind: "tool", Text: "bash gh run list", At: "10:00:02 UTC"}}
	asked := []int64{}
	tail := func(run int64) []runs.Line { asked = append(asked, run); return lines }
	working := Msgs([]pkgchat.Message{{ID: 1, Role: "user", Body: "Check the CI", RunID: 7, Pending: true}, {ID: 2, Role: "user", Body: "queued behind", Pending: true}})
	WithLines(working, tail)
	if len(asked) != 1 || asked[0] != 7 || working[1].Lines != nil {
		t.Fatalf("lines are read for the pending message with a run only: asked %v", asked)
	}
	body := string(Page(tpl, ThreadVM{Agent: "deputy-owner", ChatID: 5, Key: "k", Msgs: working, Pending: true}).Body)
	for _, want := range []string{`id="chat-live"`, `class="lrow2 k-a" data-seq="1"`, "Looking at the CI first.", `class="lrow2 k-tool" data-seq="2"`, "bash gh run list", "is working on it", `hx-trigger="every 2s"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the working thread lacks %s", want)
		}
	}
	asked = nil
	done := Msgs([]pkgchat.Message{{ID: 1, Role: "user", Body: "Check the CI", RunID: 7}, {ID: 3, Role: "agent", Body: "All green.", RunID: 7}})
	WithLines(done, tail)
	body = string(Page(tpl, ThreadVM{Agent: "deputy-owner", ChatID: 5, Key: "k", Msgs: done}).Body)
	if len(asked) != 0 || strings.Contains(body, "chat-live") || strings.Contains(body, "lrow2") || strings.Contains(body, "hx-trigger") ||
		!strings.Contains(body, "All green.") || !strings.Contains(body, `href="/runs/7"`) {
		t.Errorf("an answered turn keeps no live block but its answer and the run link (lines read: %v):\n%s", asked, body)
	}
}

// A held write is drawn in the thread with Do it and Drop, each a POST to its own route for that proposal.
func TestAHeldWriteIsDrawnWithDoItAndDrop(t *testing.T) {
	vm := ThreadVM{Agent: "deputy-owner", ChatID: 5, Proposals: []ProposalVM{{ID: 12, Line: `act {"action":"projects_create"}`, Where: "the deputy-owner's own tool"}}}
	var b strings.Builder
	if err := Templates().ExecuteTemplate(&b, "msgs", vm); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`hx-post="/chat/deputy-owner/5/proposals/12/do"`, `hx-post="/chat/deputy-owner/5/proposals/12/drop"`, ">Do it<", ">Drop<", "projects_create"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the thread does not contain %q", want)
		}
	}
}

// The thread draws a held write's arguments whole, in a collapsible block that wraps: a long argument is never cut where the owner decides.
func TestAHeldWriteIsDrawnWithItsWholeArguments(t *testing.T) {
	long := strings.Repeat("a", 3000) + "THE-END"
	vm := ThreadVM{Agent: "deputy-owner", ChatID: 5, Proposals: []ProposalVM{{ID: 3, Line: "act\n{\"text\":\"" + long + "\"}", Where: "x"}}}
	var b strings.Builder
	if err := Templates().ExecuteTemplate(&b, "msgs", vm); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "THE-END") || !strings.Contains(b.String(), "<details") {
		t.Errorf("the arguments are cut or not collapsible")
	}
	if !strings.Contains(string(css), ".chat-proposal pre") || !strings.Contains(string(css), "pre-wrap") || !strings.Contains(string(css), "overflow-wrap:anywhere") {
		t.Errorf("the proposal block has no wrapping rule in chat.css")
	}
}

// Why something failed is said above the field and nowhere among the messages, also by an answer that redraws the messages alone (PAR-189).
func TestWhyItFailedIsSaidAboveTheField(t *testing.T) {
	vm := ThreadVM{X: "pane-", Agent: "deputy-owner", ChatID: 5, Key: "k", Error: "REASON"}
	page := string((&C{tpl: Templates()}).render("thread", vm))
	if strings.Count(page, "REASON") != 1 || !strings.Contains(page, `<div class="chat-why" id="pane-chat-why"><div class="sm tiny-bad chat-err" role="alert">REASON</div></div><div class="chat-why" id="pane-chat-polled"></div><textarea`) {
		t.Errorf("the thread does not say it once, above the field:\n%s", page)
	}
	msgs := func(why, reason string) string {
		rec := httptest.NewRecorder()
		vm.Error = reason
		(&C{tpl: Templates()}).writeMsgs(rec, vm, why)
		return rec.Body.String()
	}
	if got := msgs("why_oob", "REASON"); strings.Count(got, "REASON") != 1 || !strings.Contains(got, `id="pane-chat-why" hx-swap-oob="true"><div class="sm tiny-bad chat-err"`) {
		t.Errorf("the messages alone do not send it to the place above the field:\n%s", got)
	}
	if got := msgs("why_oob", ""); !strings.Contains(got, `<div class="chat-why" id="pane-chat-why" hx-swap-oob="true"></div>`) {
		t.Errorf("a button that worked does not take the reason before it away:\n%s", got)
	}
	for _, reason := range []string{"REASON", ""} {
		if got := msgs("polled_oob", reason); strings.Contains(got, `id="pane-chat-why"`) || !strings.Contains(got, `id="pane-chat-polled" hx-swap-oob="true">`) {
			t.Errorf("the poll (%q) has its own place and leaves a button's reason alone:\n%s", reason, got)
		}
	}
}

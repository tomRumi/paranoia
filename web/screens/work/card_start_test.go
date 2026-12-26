package work

import (
	"encoding/json"
	"html/template"
	"strings"
	"testing"

	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/runlimit"
)

func cardPanelHTML(t *testing.T, vm cardPage) string {
	t.Helper()
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(funcs()).ParseFS(tplFS, "templates/*.html"))
	return string(w.render("card_panel", &vm))
}

// Journey 4 UX note (Card): there was no Start. The owner had to change the Stage dropdown in Properties. A card in the Backlog has a Start button: it moves the card to the first working
// stage, and says which. The dropdown stays for the owner who wants another stage.
func TestACardInTheBacklogHasAStartButton(t *testing.T) {
	s := cardPanelHTML(t, cardPage{Key: "JR-1", CanStart: true, StartTo: "refine", StartName: "Refinement"})
	for _, want := range []string{`id="card-start"`, `action="/cards/JR-1/move"`, `name="to" value="refine"`, ">Start<", "Refinement", `id="card-stage"`} {
		if !strings.Contains(s, want) {
			t.Errorf("the panel lacks %q:\n%s", want, s)
		}
	}
	if s := cardPanelHTML(t, cardPage{Key: "JR-1"}); strings.Contains(s, `id="card-start"`) {
		t.Errorf("a card that is not in the Backlog offers Start")
	}
}

// startOf is the first working stage of the card's workflow (not Backlog, Blocked or Done), the one Start moves a Backlog card to; none: no Start.
func TestTheStartStageIsTheFirstWorkingStage(t *testing.T) {
	opts := []opt{{"backlog", "Backlog", true}, {"refine", "Refinement", false}, {"build", "Build", false}, {"done", "Done", false}, {"blocked", "Blocked", false}}
	if k, n := startOf(opts, map[string]string{"done": "done", "blocked": "blocked", "backlog": "backlog"}); k != "refine" || n != "Refinement" {
		t.Errorf("start: %q %q", k, n)
	}
	if k, _ := startOf([]opt{{"backlog", "Backlog", true}, {"done", "Done", false}}, map[string]string{"done": "done", "backlog": "backlog"}); k != "" {
		t.Errorf("a workflow with no working stage has a start: %q", k)
	}
}

// A blocked card says what to do and links to the page that fixes it: for a setup problem (INFRA) the page that shows what each run gets and what it lacks.
func TestABlockedSetupProblemLinksToWhatEachRunGets(t *testing.T) {
	if h, l := defaultFix("INFRA", "jr1", ""); h != "/projects/jr1/environment/plan" || !strings.Contains(strings.ToLower(l), "what each run gets") {
		t.Errorf("INFRA: %q %q", h, l)
	}
	if h, _ := defaultFix("AGENT", "jr1", ""); h != "" {
		t.Errorf("a block of the agent's own has a setup link: %q", h)
	}
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(funcs()).ParseFS(tplFS, "templates/*.html"))
	s := string(w.render("card_page", &cardPage{Key: "JR-1", BlockedText: "The run could not start.", FixHref: "/projects/jr1/environment/plan", FixText: "Open what each run gets", Env: &envVM{Name: "e"}})) // the reason is in the banner at the top of the card page (UX pass, should-fix 11)
	if !strings.Contains(s, `id="blocked-fix" href="/projects/jr1/environment/plan"`) {
		t.Errorf("the blocked text has no link to the fix:\n%s", s)
	}
}

// One fix link per stop: the board tile and the card page take the same default (defaultFix), so a block that names no page links to the same one on both; a tools image that is not
// built links to Health on both (the run page's rule is ready.ImageNotBuilt, the same).
func TestTheBoardTileAndTheCardShareOneDefaultFix(t *testing.T) {
	for _, c := range []struct{ tag, reason, href string }{
		{"INFRA", "This step could not start 4 times in a row. The git helper could not bring the branch: Trying to pull localhost/ao-tools-build:1 failed.", "/health#box-images"},
		{"INFRA", "The egress proxy is down.", "/projects/jr1/environment/plan"},
		{"AGENT", "The agent asked something.", "/card/JR-1"},
	} {
		bh, _ := blockedFix("JR-1", "jr1", c.tag, "", "", c.reason)
		if bh != c.href {
			t.Errorf("board tile for %q: %q, want %q", c.reason, bh, c.href)
		}
		if ch, _ := defaultFix(c.tag, "jr1", c.reason); ch != "" && ch != bh {
			t.Errorf("card %q and tile %q differ for %q", ch, bh, c.reason)
		}
	}
	if h, _ := blockedFix("JR-1", "jr1", "INFRA", "/x", "X", "anything"); h != "/x" {
		t.Errorf("a recorded fix does not win: %q", h)
	}
}

// Real run 4 (problem 6): the add-card dialog tells the owner what a criterion is judged on, so nobody writes "main contains ..." and waits for it before Publish.
func TestTheAddCardCriteriaBoxSaysCriteriaAreJudgedOnTheCardsBranch(t *testing.T) {
	b, err := tplFS.ReadFile("templates/dialog.html")
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); !strings.Contains(s, "judged on the card's branch") || !strings.Contains(s, "Publish merges it into main") {
		t.Errorf("the criteria box does not say what criteria are judged on:\n%s", s)
	}
}

// Real run 4 (problem 8): the card's Gate state listed Screenshots on a files project. It asks the same question as the gates (evidence.Asked).
func TestTheGateStateListsOnlyWhatTheProjectIsAsked(t *testing.T) {
	n := &graph.Node{ID: "n11", Type: graph.Gate}
	n.Cfg.Evidence = graph.EvidenceList{{Kind: "screenshot", Label: "Screenshots", Required: true}, {Kind: "diff", Label: "Diff", Required: true}, {Kind: "screenshot", Label: "More shots", Required: false}}
	labels := func(kind string) string {
		var l []string
		for _, e := range gateEvidence(n, kind) {
			l = append(l, e.Label)
		}
		return strings.Join(l, ",")
	}
	for kind, want := range map[string]string{"files": "Diff", " Files": "Diff", "web": "Screenshots,Diff,More shots", "": "Screenshots,Diff,More shots"} {
		if got := labels(kind); got != want {
			t.Errorf("project kind %q: gate state lists %q, want %q", kind, got, want)
		}
	}
}

// Bundle U item 6: the card's Gate state names what the gate asks of THIS project: a files project (no tool server) is asked a look of its own, not a read of "the target system".
func TestTheGateStateLabelsFollowTheProjectsKind(t *testing.T) {
	n := &graph.Node{ID: "n11", Type: graph.Gate}
	n.Cfg.Evidence = graph.EvidenceList{
		{Kind: "reviewer_check", Label: "Reviewer read the target system", Required: true, Check: json.RawMessage(`{"server_not":"project_memory","class":"read"}`)},
		{Kind: "reviewer_check", Label: "Reviewer ran the checks itself", Required: true, Check: json.RawMessage(`{"artifact_or_step":true}`)},
		{Kind: "diff", Label: "Diff", Required: true},
	}
	labels := func(kind string) string {
		var l []string
		for _, e := range gateEvidence(n, kind) {
			l = append(l, e.Label)
		}
		return strings.Join(l, " | ")
	}
	if got := labels("web"); got != "Reviewer read the target system | Reviewer ran the checks itself | Diff" {
		t.Errorf("web project: %q", got)
	}
	got := labels("files")
	if strings.Contains(got, "target system") || strings.Contains(got, "checks itself") || !strings.Contains(got, "looked at the change itself") || !strings.HasSuffix(got, "| Diff") {
		t.Errorf("files project: %q", got)
	}
}

func TestALongBlockReasonIsFoldedUnderItsStart(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(funcs()).ParseFS(tplFS, "templates/*.html"))
	long := "The run could not start. " + strings.Repeat("podman said no; ", 40) + "END-reason"
	s := string(w.render("card_page", &cardPage{Key: "JR-1", BlockedText: long, Env: &envVM{Name: "e"}}))
	head, rest, folded := strings.Cut(s, `<details class="long-text">`)
	if !folded || strings.Contains(head, "END-reason") || !strings.Contains(rest, "END-reason") {
		t.Errorf("a long reason is not folded with the whole text behind it:\n%.600s", s)
	}
}

// PAR-231: a blocked card and the history row of a retried run say the limit and the last started call.
func TestTheCardSaysTheLimitOfItsRun(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(funcs()).ParseFS(tplFS, "templates/*.html"))
	h := &runlimit.Hit{Memory: true, MemoryMax: "3g", LastCall: "Bash {<x>}"}
	s := string(w.render("card_page", &cardPage{Key: "JR-1", BlockedText: "harness crash (exit 13)", blockLimit: blockLimit{Limit: h, LimitHref: runlimit.Href("jr1")}, Env: &envVM{Name: "e"}, Activity: []actVM{{ID: 9, Who: "system", Text: "retried", rowLimit: rowLimit{Limit: h}}}}))
	for _, want := range []string{`id="blocked-limit"`, `href="/projects/jr1/container#env-limits"`} {
		if !strings.Contains(s, want) {
			t.Errorf("lacks %q", want)
		}
	}
	if n := strings.Count(s, "memory limit of 3 GB. Last tool call that had started: <code class=\"text-break\">Bash {&lt;x&gt;}</code>"); n != 2 {
		t.Errorf("said %d times, want banner and history row:\n%s", n, s)
	}
}

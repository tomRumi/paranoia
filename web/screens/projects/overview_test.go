package projects_test

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"regexp"
	"strings"
	"testing"

	envsvc "agent_orchestrator/pkg/service/environment"
	"agent_orchestrator/pkg/store"
)

// Journey 3, step 3.2 (red list 2026-11-20): the project page names the agents the template brought, each linked to its page; the binding is one plain summary of what is missing that
// links to the Environment tab; the page shows no node id, no "server slot" and no binding name the owner never chose; it has one primary action.
func TestTheProjectPageNamesItsAgentsAndSaysWhatIsMissingInOneLine(t *testing.T) {
	_, ts := newSite(t, &flaky{written: map[string]string{}})
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", form) // the software template: architect, engineer, reviewer and tester
	_, page, _ := send(t, c, ts, "GET", "/projects/guinea", nil)
	for _, a := range []string{"architect", "engineer", "reviewer", "tester"} {
		if !strings.Contains(page, `href="/agents/`+a+`/config"`) {
			t.Errorf("the page does not link to the agent %s", a)
		}
	}
	if !regexp.MustCompile(`id="missing-summary"[\s\S]*?<a [^>]*href="/projects/guinea/(?:container|targets|environment)[#"]`).MatchString(page) {
		t.Errorf("there is no summary of what is missing that links to the Environment tab:\n%s", page)
	}
	for _, bad := range []string{"server slot", "project-guinea", "data-finding", "cannot run software yet"} {
		if strings.Contains(page, bad) {
			t.Errorf("the page still says %q", bad)
		}
	}
	if m := regexp.MustCompile(`\bn\d{1,2}\b`).FindString(visibleText(page)); m != "" {
		t.Errorf("the page shows the node id %q", m)
	}
	if n := strings.Count(page, `id="primary-action"`); n != 1 {
		t.Errorf("the page has %d primary actions, want 1", n)
	}
	if !regexp.MustCompile(`id="primary-action"[^>]*href="/projects/guinea/(?:container|targets|environment)`).MatchString(page) && !regexp.MustCompile(`href="/projects/guinea/(?:container|targets|environment)[^"]*"[^>]*id="primary-action"`).MatchString(page) {
		t.Errorf("while something is missing the one primary action leads to the tab that fixes it")
	}
}

// Journey 3.8 (2026-11-21): the project's code host and repository are picked from the project page by a click: its header links to the pick, whatever is missing.
func TestTheProjectPageLinksToItsCodeHostPick(t *testing.T) {
	_, ts := newSite(t, &flaky{written: map[string]string{}})
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", form)
	_, page, _ := send(t, c, ts, "GET", "/projects/guinea", nil)
	if !regexp.MustCompile(`<a [^>]*href="/projects/guinea/code-host"[^>]*>Code host</a>`).MatchString(page) {
		t.Errorf("the project page has no Code host link to the pick:\n%s", page)
	}
	send(t, c, ts, "POST", "/projects/new", map[string][]string{"slug": {"fine"}, "prefix": {"FIN"}, "workflow": {"skeleton"}, "kind": {"software"}})
	if _, p2, _ := send(t, c, ts, "GET", "/projects/fine", nil); !strings.Contains(p2, `href="/projects/fine/code-host"`) {
		t.Errorf("a project with nothing missing has no Code host link either:\n%s", p2)
	}
}

// A project that can run its workflow says so and its one primary action is the board.
func TestAProjectThatCanRunHasTheBoardAsItsOneAction(t *testing.T) {
	pool, ts := newSite(t, &flaky{written: map[string]string{}})
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", map[string][]string{"slug": {"fine"}, "prefix": {"FIN"}, "workflow": {"skeleton"}, "kind": {"software"}})
	declared(t, pool, "fine")
	_, page, _ := send(t, c, ts, "GET", "/projects/fine", nil)
	if strings.Contains(page, `id="missing-summary"`) || !strings.Contains(page, `id="ready-summary"`) {
		t.Errorf("a project with nothing missing shows a missing summary or no ready line:\n%s", page)
	}
	if n := strings.Count(page, `id="primary-action"`); n != 1 || !strings.Contains(page, `href="/board/fine"`) {
		t.Errorf("want one primary action to the board, got %d", n)
	}
}

var tagRe = regexp.MustCompile(`(?s)<(script|style)[^>]*>.*?</(script|style)>|<[^>]+>`)

// visibleText is the page without its markup (the text the owner reads).
func visibleText(html string) string { return tagRe.ReplaceAllString(html, " ") }

// The New project page explains Slug and Kind and says what the chosen template brings; its inputs are styled (the shell's classes).
func TestTheNewProjectPageExplainsItsFieldsAndWhatTheTemplateBrings(t *testing.T) {
	_, ts := newSite(t, &flaky{written: map[string]string{}})
	_, page, _ := send(t, login(t, ts, "boss"), ts, "GET", "/projects/new", nil)
	text := visibleText(page)
	for _, want := range []string{"short name", "Kind", "what it is for"} {
		if !strings.Contains(strings.ToLower(text), strings.ToLower(want)) {
			t.Errorf("the page does not explain with %q", want)
		}
	}
	if !strings.Contains(page, `id="f-kind"`) || strings.Contains(page, `<input name="kind"`) {
		t.Errorf("Kind is still a free-text field")
	}
	for _, id := range []string{`id="f-slug"`, `id="f-prefix"`} {
		if !regexp.MustCompile(`<input class="inp"[^>]*` + id).MatchString(page) {
			t.Errorf("the input %s is not styled", id)
		}
	}
	for _, sel := range []string{`<select class="sel"[^>]*id="f-workflow"`, `<select class="sel"[^>]*id="f-kind"`} {
		if !regexp.MustCompile(sel).MatchString(page) {
			t.Errorf("a select is not styled: %s", sel)
		}
	}
	if !strings.Contains(page, `data-template="software"`) || !strings.Contains(page, "architect") || !strings.Contains(page, "engineer") {
		t.Errorf("the page does not say what the software template brings (its agents):\n%s", page)
	}
}

// Journey 3, no false green: the overview and the Projects list judge by the plan page's findings, not by the workflow binding alone. A harness that needs a command in the image while
// the image was never checked, or was checked and lacks it, is not "Ready to run"; a checked image with it is.
func TestTheOverviewAndTheListAreNotGreenWhileThePlanHasAProblem(t *testing.T) {
	pool, ts := newSite(t, &flaky{written: map[string]string{}})
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", map[string][]string{"slug": {"plain"}, "prefix": {"PLN"}, "workflow": {"skeleton"}, "kind": {"software"}})
	declared(t, pool, "plain")
	folderMade(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO ao.harness_versions(name, version, path, tree_sha256, manifest) VALUES ('probe','1','/x','x','{"needs":["jq"]}')`); err != nil {
		t.Fatal(err)
	}
	cur, err := (&envsvc.Service{UoW: store.UnitOfWork{DB: pool}}).Find(ctx, envsvc.Ref{Project: "plain"})
	if err != nil || cur.Image.Digest == "" {
		t.Fatalf("the project's image: %v %+v", err, cur.Image)
	}
	check := func(label string, green bool) {
		t.Helper()
		_, page, _ := send(t, c, ts, "GET", "/projects/plain", nil)
		_, list, _ := send(t, c, ts, "GET", "/projects", nil)
		gotPage := strings.Contains(page, `id="ready-summary"`) && !strings.Contains(page, `id="missing-summary"`)
		gotList := strings.Contains(list, "ready to run") && !strings.Contains(list, "needs setup before it can run")
		if gotPage != green || gotList != green {
			t.Errorf("%s: overview green=%v list green=%v, want %v", label, gotPage, gotList, green)
		}
	}
	check("image never checked", false)
	pool.Exec(ctx, `INSERT INTO ao.image_checks(digest, probed, missing) VALUES ($1, '{jq}', '{jq}')`, cur.Image.Digest)
	check("image lacks jq", false)
	pool.Exec(ctx, `UPDATE ao.image_checks SET missing='{}' WHERE digest=$1`, cur.Image.Digest)
	check("checked, has it", true)
}

// An incomplete memory and vault folder is not "nothing is missing": the page says it is not ready and why.
func TestAnIncompleteCreationIsNotReady(t *testing.T) {
	b := &flaky{written: map[string]string{}}
	b.failVault = true
	_, ts := newSite(t, b)
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", map[string][]string{"slug": {"half"}, "prefix": {"HLF"}, "workflow": {"skeleton"}, "kind": {"software"}})
	_, page, _ := send(t, c, ts, "GET", "/projects/half", nil)
	if !strings.Contains(page, `id="creation-state"`) || !strings.Contains(page, "incomplete") {
		t.Fatalf("the fixture did not leave the creation incomplete:\n%s", page)
	}
	if strings.Contains(page, "nothing is missing") || strings.Contains(page, `id="ready-summary"`) {
		t.Errorf("the page says nothing is missing next to an incomplete memory and vault folder:\n%s", page)
	}
}

// An incomplete memory and vault folder is not "ready to run" on the list either: the Projects list and the overview read one list (the Environment summary and the plan page: pkg/service/environment, TestAnIncompleteFolderIsRedOnEveryPage).
func TestTheListIsNotGreenWhileTheMemoryOrVaultFolderIsIncomplete(t *testing.T) {
	pool, ts := newSite(t, &flaky{written: map[string]string{}})
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", map[string][]string{"slug": {"plain"}, "prefix": {"PLN"}, "workflow": {"skeleton"}, "kind": {"software"}})
	declared(t, pool, "plain")
	folderMade(t, pool)
	ctx := context.Background()
	cur, err := (&envsvc.Service{UoW: store.UnitOfWork{DB: pool}}).Find(ctx, envsvc.Ref{Project: "plain"})
	if err != nil || cur.Image.Digest == "" {
		t.Fatalf("the project's image: %v %+v", err, cur.Image)
	}
	pool.Exec(ctx, `INSERT INTO ao.image_checks(digest, probed, missing) VALUES ($1, '{}', '{}')`, cur.Image.Digest)
	check := func(label string, green bool) {
		t.Helper()
		_, list, _ := send(t, c, ts, "GET", "/projects", nil)
		_, page, _ := send(t, c, ts, "GET", "/projects/plain", nil)
		gotList := strings.Contains(list, "ready to run") && !strings.Contains(list, "needs setup before it can run")
		gotPage := strings.Contains(page, `id="ready-summary"`) && !strings.Contains(page, `id="missing-summary"`)
		if gotList != green || gotPage != green {
			t.Errorf("%s: list green=%v overview green=%v, want %v", label, gotList, gotPage, green)
		}
	}
	check("a complete folder", true)
	if _, err := pool.Exec(ctx, `UPDATE ao.project_provision SET status='failed', detail='the vault did not answer' WHERE step='vault' AND project_id=(SELECT id FROM ao.projects WHERE slug='plain')`); err != nil {
		t.Fatal(err)
	}
	check("the vault folder is not made", false)
}

// folderMade records the memory and vault steps of every project that has none (the seeded fixtures were never provisioned), so only the project under test can be incomplete.
func folderMade(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO ao.project_provision(project_id, step, status, detail) SELECT p.id, s, 'ok', '' FROM ao.projects p, unnest('{memory,vault}'::text[]) s ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
}

// Run e, 4.3: readiness must not be green while the tester's pass is bound to be refused. A project of the software template (it has a tester) that declares no evidence kind says so in
// the missing-summary, in plain words, with a link to the evidence field itself; declaring a kind takes the line away.
func TestAProjectWithATesterAndNoEvidenceKindIsNotReadyAndLinksToTheField(t *testing.T) {
	pool, ts := newSite(t, &flaky{written: map[string]string{}})
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", form)
	line := regexp.MustCompile(`(?s)<li data-gap>[^<]*evidence kind[^<]*<a class="link" href="([^"]*)"`)
	_, page, _ := send(t, c, ts, "GET", "/projects/guinea", nil)
	m := line.FindStringSubmatch(page)
	if m == nil || m[1] != "/projects/guinea/settings#evidence_kind" {
		t.Fatalf("no line about the evidence kind linking to the field:\n%s", page)
	}
	pool.Exec(context.Background(), `UPDATE ao.projects SET evidence='{"kind":"files"}' WHERE slug='guinea'`)
	if _, page, _ = send(t, c, ts, "GET", "/projects/guinea", nil); line.MatchString(page) {
		t.Errorf("the line stays with a kind declared:\n%s", page)
	}
}

// declared is what the owner does on the project's settings once: writes the goals (a run starts from them) and the kind of proof a tester's pass rests on. A project whose workflow has a tester is not ready without either.
func declared(t *testing.T, pool *pgxpool.Pool, slug string) {
	t.Helper()
	// declared evidence and goals, and switched on: the project the overview calls Ready to run (a project that is off says so instead)
	if _, err := pool.Exec(context.Background(), `UPDATE ao.projects SET evidence='{"kind":"files"}', goals='Ship it well.', active=true WHERE slug=$1`, slug); err != nil {
		t.Fatal(err)
	}
}

// b7 / c11 (real runs 2 and 3): a project that is switched off is not "Ready to run": the overview says it is off and has a Switch on there; the press switches it on, and the same page then says Ready.
func TestAProjectThatIsOffSaysSoAndSwitchesOnFromTheOverview(t *testing.T) {
	pool, ts := newSite(t, &flaky{written: map[string]string{}})
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", map[string][]string{"slug": {"fine"}, "prefix": {"FIN"}, "workflow": {"skeleton"}, "kind": {"software"}})
	declared(t, pool, "fine")
	if _, err := pool.Exec(context.Background(), `UPDATE ao.projects SET active=false WHERE slug='fine'`); err != nil {
		t.Fatal(err)
	}
	_, page, _ := send(t, c, ts, "GET", "/projects/fine", nil)
	if strings.Contains(page, "Ready to run") || !strings.Contains(page, `id="off-summary"`) || !strings.Contains(strings.ToLower(visibleText(page)), "switched off") {
		t.Errorf("a project that is off is not said to be off:\n%s", page)
	}
	if !regexp.MustCompile(`<form method="post" action="/projects/fine/switch-on"[^>]*>[\s\S]*?id="switch-on"[^>]*>Switch on</button>`).MatchString(page) {
		t.Errorf("the overview has no Switch on:\n%s", page)
	}
	if code, _, _ := send(t, c, ts, "POST", "/projects/fine/switch-on", map[string][]string{}); code != 303 {
		t.Fatalf("Switch on: %d", code)
	}
	var on bool
	pool.QueryRow(context.Background(), `SELECT active FROM ao.projects WHERE slug='fine'`).Scan(&on)
	if !on {
		t.Error("the project is still off")
	}
	_, page, _ = send(t, c, ts, "GET", "/projects/fine", nil)
	if !strings.Contains(page, `id="ready-summary"`) || strings.Contains(page, `id="switch-on"`) {
		t.Errorf("a project that is on is not Ready, or still offers Switch on:\n%s", page)
	}
}

// A project with something missing is not switched on by that button: the refusal is the overview's own list.
func TestSwitchOnIsRefusedWhileSomethingIsMissing(t *testing.T) {
	pool, ts := newSite(t, &flaky{written: map[string]string{}})
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", form) // the software template: its environment is not answered yet
	pool.Exec(context.Background(), `UPDATE ao.projects SET active=false WHERE slug='guinea'`)
	if code, _, _ := send(t, c, ts, "POST", "/projects/guinea/switch-on", map[string][]string{}); code != 422 {
		t.Errorf("Switch on with gaps: %d, want 422", code)
	}
	var on bool
	pool.QueryRow(context.Background(), `SELECT active FROM ao.projects WHERE slug='guinea'`).Scan(&on)
	if on {
		t.Error("a project with gaps was switched on")
	}
}

// Switch on is one write: the project goes on and the history row says so, in one transaction. When the history row cannot be written the project stays off (no switch without its audit row).
func TestSwitchOnWritesItsHistoryRowOrDoesNothing(t *testing.T) {
	pool, ts := newSite(t, &flaky{written: map[string]string{}})
	c := login(t, ts, "boss")
	ctx := context.Background()
	send(t, c, ts, "POST", "/projects/new", map[string][]string{"slug": {"fine"}, "prefix": {"FIN"}, "workflow": {"skeleton"}, "kind": {"software"}})
	declared(t, pool, "fine")
	pool.Exec(ctx, `UPDATE ao.projects SET active=false WHERE slug='fine'`)
	rows := func() (n int) {
		pool.QueryRow(ctx, `SELECT count(*) FROM ao.history h JOIN ao.projects p ON p.id=h.project_id WHERE p.slug='fine' AND h.summary LIKE 'switched fine on%'`).Scan(&n)
		return
	}
	on := func() (b bool) {
		pool.QueryRow(ctx, `SELECT active FROM ao.projects WHERE slug='fine'`).Scan(&b)
		return
	}
	// the audit row cannot be written: nothing changes
	for _, q := range []string{
		`CREATE FUNCTION ao.t_nohist() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no history'; END $$`,
		`CREATE TRIGGER t_nohist BEFORE INSERT ON ao.history FOR EACH ROW WHEN (NEW.summary LIKE 'switched fine on%') EXECUTE FUNCTION ao.t_nohist()`} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, _ := send(t, c, ts, "POST", "/projects/fine/switch-on", map[string][]string{}); code != 503 {
		t.Errorf("Switch on with the history refused: %d, want 503", code)
	}
	if on() {
		t.Error("the project went on with no history row")
	}
	pool.Exec(ctx, `DROP TRIGGER t_nohist ON ao.history`)
	if code, _, _ := send(t, c, ts, "POST", "/projects/fine/switch-on", map[string][]string{}); code != 303 {
		t.Fatalf("Switch on: %d", code)
	}
	if !on() || rows() != 1 {
		t.Errorf("on=%v, history rows %d; want on with one row", on(), rows())
	}
	send(t, c, ts, "POST", "/projects/fine/switch-on", map[string][]string{}) // already on: no second row
	if rows() != 1 {
		t.Errorf("a second press wrote another row: %d", rows())
	}
}

// An archived project offers no Switch on (it would only be refused).
func TestAnArchivedProjectOffersNoSwitchOn(t *testing.T) {
	pool, ts := newSite(t, &flaky{written: map[string]string{}})
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", map[string][]string{"slug": {"fine"}, "prefix": {"FIN"}, "workflow": {"skeleton"}, "kind": {"software"}})
	declared(t, pool, "fine")
	pool.Exec(context.Background(), `UPDATE ao.projects SET active=false, archived_at=now() WHERE slug='fine'`)
	_, page, _ := send(t, c, ts, "GET", "/projects/fine", nil)
	if strings.Contains(page, `id="switch-on"`) {
		t.Errorf("an archived project offers Switch on:\n%s", page)
	}
}

// The deputy gap stops a Switch on: the Done check of every project is the deputy's (a deputy-owner on a provider that signs in with nothing, beside agents on a real one, can only say cannot_check). The
// refusal is the overview's own list, and the list links to the agent's Config page, where the fix is. The deputy is found by its move role and the placeholder by its sign-in kind, never by a name.
func TestSwitchOnIsRefusedWhileTheDeputyHasNoRealProvider(t *testing.T) {
	ctx := context.Background()
	pool, ts := newSite(t, &flaky{written: map[string]string{}})
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", map[string][]string{"slug": {"fine"}, "prefix": {"FIN"}, "workflow": {"skeleton"}, "kind": {"software"}})
	declared(t, pool, "fine")
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`UPDATE ao.projects SET active=false WHERE slug='fine'`)
	x(`INSERT INTO ao.providers(name,wire,base_url,auth) VALUES ('real','openai','https://api.real.example/v1','bearer')`)
	x(`INSERT INTO ao.provider_models(provider_id,model) SELECT id,'m' FROM ao.providers WHERE name='real'`)
	x(`UPDATE ao.agent_versions SET provider_id=(SELECT id FROM ao.providers WHERE name='real'), model='m' WHERE id=(SELECT current_version_id FROM ao.agents WHERE move_role='engineer')`)
	code, page, _ := send(t, c, ts, "POST", "/projects/fine/switch-on", map[string][]string{})
	if code != 422 || !strings.Contains(page, "has no real provider") {
		t.Fatalf("Switch on with the deputy on the placeholder beside a real engineer: %d, want 422 with the deputy gap in the missing list:\n%s", code, page)
	}
	if !strings.Contains(page, `href="/agents/deputy-owner/config"`) {
		t.Errorf("the refusal has no link to the deputy's Config page:\n%s", page)
	}
	var on bool
	pool.QueryRow(ctx, `SELECT active FROM ao.projects WHERE slug='fine'`).Scan(&on)
	if on {
		t.Error("the project was switched on with the deputy gap")
	}
	x(`UPDATE ao.agent_versions SET provider_id=(SELECT id FROM ao.providers WHERE name='real'), model='m' WHERE id=(SELECT current_version_id FROM ao.agents WHERE move_role='deputy-owner')`)
	if code, _, _ := send(t, c, ts, "POST", "/projects/fine/switch-on", map[string][]string{}); code != 303 {
		t.Errorf("Switch on with the deputy on a real provider: %d, want 303", code)
	}
}

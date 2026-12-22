package workflows_test

import (
	"context"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/graph"
)

// A save says which version it edits. Two tabs load v1; the first saves v2; the second's save (canvas or moves form) is refused in words and writes nothing, so it
// never puts v1's graph back over v2.
func TestAStaleSaveIsRefusedAndNeverRevertsTheOtherSave(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	g := s.canvasGraph(boss, "skeleton")
	_, movesPage := s.get(boss, "/workflows/skeleton/moves?role=tester")
	stale := baseOf(movesPage)
	cfgOf(g, "n3")["name"] = "First tab"
	if code, a := s.postGraph(boss, "skeleton", "save", g, ""); code != 200 || a.Version != 2 {
		t.Fatalf("the first save: %d %+v", code, a)
	}
	cfgOf(g, "n6")["name"] = "Second tab" // still on v1: s.bases was not reloaded
	cfgOf(g, "n3")["name"] = "Do the work"
	code, a := s.postGraph(boss, "skeleton", "save", g, "")
	if code != 422 || !strings.Contains(a.Error, "version 2 was saved meanwhile") {
		t.Fatalf("a save on v1 after v2: %d %+v", code, a)
	}
	code, page := s.form(boss, "/workflows/skeleton/moves", url.Values{"role": {"tester"}, "m": {"qa>build"}, "base": {itoa(stale)}})
	if code != 422 || !strings.Contains(html.UnescapeString(page), "version 2 was saved meanwhile") {
		t.Fatalf("a moves save on v1 after v2: %d", code)
	}
	var n int
	var name string
	s.q(`SELECT count(*) FROM ao.workflow_versions v JOIN ao.workflows w ON w.id=v.workflow_id WHERE w.slug='skeleton'`, &n)
	s.q(`SELECT v.graph->'nodes'->2->'cfg'->>'name' FROM ao.workflows w JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.slug='skeleton'`, &name)
	if n != 2 || name != "First tab" {
		t.Fatalf("stale saves wrote: %d versions, current n3 %q", n, name)
	}
}

// A save cannot take a working card off the board: demo runs its own copy of skeleton and has a card in Build; a version of demo's workflow without the build stage is
// refused, with the card in words, by validate and by save. The same graph saved on the template skeleton passes: no project is bound to a template, so its save is
// Validate only and changes no project's gates (design fn-projenv 11).
func TestASaveThatDropsAWorkingCardsStageIsRefused(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	boss, guest := s.client("boss"), s.client("guest")
	eng, _ := engine.New(s.pool, engine.Deps{}, engine.Config{})
	var card int64
	s.q(`SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.slug='demo' ORDER BY c.no LIMIT 1`, &card)
	tx, _ := s.pool.Begin(ctx)
	if err := eng.Place(ctx, tx, card, "build", contract.ActorID(s.owner)); err != nil {
		t.Fatal(err)
	}
	tx.Commit(ctx)
	g := s.canvasGraph(boss, "project-demo")
	cfgOf(g, "n2")["key"] = "make"
	g["moves"] = map[string]any{"owner": [][2]string{{"backlog", "make"}}}
	for _, what := range []string{"validate", "save"} {
		_, a := s.postGraph(boss, "project-demo", what, g, "")
		found := false
		for _, f := range a.Findings {
			found = found || (strings.Contains(f.Text, "DEMO-1") && strings.Contains(f.Text, "build"))
		}
		if !found {
			t.Fatalf("%s names the card that would leave the board: %+v", what, a)
		}
	}
	var n int
	s.q(`SELECT count(*) FROM ao.workflow_versions v JOIN ao.workflows w ON w.id=v.workflow_id WHERE w.slug='project-demo'`, &n)
	if n != 1 {
		t.Fatalf("the refused save wrote a version: %d", n)
	}
	// the template: Validate only, bound by no project
	s.canvasGraph(boss, "skeleton")
	if code, a := s.postGraph(boss, "skeleton", "save", g, ""); code != 200 || len(a.Bound) != 0 {
		t.Fatalf("a template's save checks no project: %d %+v", code, a)
	}
	// Validate asks the broker: the owner's
	if code, _ := s.postGraph(guest, "project-demo", "validate", g, ""); code != 403 {
		t.Fatalf("a member cannot validate: %d", code)
	}
}

// Duplicate of a version that now breaks a rule shows the findings, not a count: the tester agent is archived, so skeleton's QA step names an agent that is gone.
func TestADuplicateThatFailsShowsItsFindings(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if _, err := s.pool.Exec(context.Background(), `UPDATE ao.agents SET archived_at=now() WHERE name='tester'`); err != nil {
		t.Fatal(err)
	}
	code, page := s.form(boss, "/workflows/skeleton/duplicate", url.Values{"slug": {"copy-flow"}})
	page = html.UnescapeString(page)
	if code != 422 || !strings.Contains(page, `n6: agent "tester" does not exist`) {
		t.Fatalf("the duplicate's refusal shows the finding: %d", code)
	}
}

// The mockup's gaps: New workflow (an empty trigger to Done graph that passes the rules), Restore this version (a new version, through the same checks), Duplicate
// from the list row, and the line that says the seed no longer updates a workflow saved in the designer.
func TestNewRestoreAndTheDesignerLine(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	_, list := s.get(boss, "/workflows")
	if !strings.Contains(list, `id="wf-new"`) || !strings.Contains(list, `href="/workflows?from=skeleton#wf-new-form"`) {
		t.Fatal("the list has New workflow and a Duplicate on each row")
	}
	if code, body := s.form(boss, "/workflows/new", url.Values{"name": {"Newsletter"}, "slug": {"newsletter"}}); code != 303 {
		t.Fatalf("new workflow: %d %s", code, body)
	}
	if code, a := s.postGraph(boss, "newsletter", "validate", s.canvasGraph(boss, "newsletter"), ""); code != 200 || len(a.Findings) != 0 {
		t.Fatalf("the new workflow passes the rules: %d %+v", code, a)
	}
	if code, _ := s.form(boss, "/workflows/new", url.Values{"slug": {"copy2"}, "from": {"skeleton"}}); code != 303 {
		t.Fatalf("new from a workflow is a duplicate: %d", code)
	}
	_, seedPage := s.get(boss, "/workflows/skeleton")
	if strings.Contains(seedPage, "seed updates no longer apply") {
		t.Fatal("a seed version carries no designer line")
	}
	g := s.canvasGraph(boss, "skeleton")
	cfgOf(g, "n3")["name"] = "Build it"
	if code, _ := s.postGraph(boss, "skeleton", "save", g, ""); code != 200 {
		t.Fatal("save")
	}
	_, page := s.get(boss, "/workflows/skeleton")
	if !strings.Contains(page, "Saved in the designer: seed updates no longer apply to this workflow") {
		t.Fatal("the designer line is shown on a workflow saved in the GUI")
	}
	// Restore v1 from the versions tab: v3 is v1's graph; a stale restore is refused
	_, vp := s.get(boss, "/workflows/skeleton/versions?b=1")
	if !strings.Contains(vp, `id="restore"`) {
		t.Fatal("the versions tab offers Restore for an old version")
	}
	base := baseOf(vp)
	if code, body := s.form(boss, "/workflows/skeleton/restore", url.Values{"version": {"1"}, "base": {itoa(base)}}); code != 303 {
		t.Fatalf("restore: %d %s", code, body)
	}
	var ver int
	var name string
	s.q(`SELECT v.version FROM ao.workflows w JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.slug='skeleton'`, &ver)
	s.q(`SELECT v.graph->'nodes'->2->'cfg'->>'name' FROM ao.workflows w JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.slug='skeleton'`, &name)
	if ver != 3 || name != "Do the work" {
		t.Fatalf("restore saved v1's graph as v3: v%d %q", ver, name)
	}
	if code, _ := s.form(boss, "/workflows/skeleton/restore", url.Values{"version": {"2"}, "base": {itoa(base)}}); code != 422 {
		t.Fatalf("a stale restore is refused: %d", code)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// m1 restore drill: a stored version may carry an evidence kind retired since it was saved (a restored export). The canvas draws that finding as the version opens, not only
// after Validate; a valid version opens with none.
func TestAStoredVersionOpensWithItsRetiredKindDrawn(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if _, page := s.get(boss, "/workflows/software"); strings.Contains(page, "is retired") {
		t.Fatal("a valid version opens with a retired finding")
	}
	// a version stored before the kind was retired (versions are immutable: a new one, written as an import writes it)
	ctx := context.Background()
	var wid, by int64
	var raw []byte
	var ver int
	if err := s.pool.QueryRow(ctx, `SELECT w.id, v.graph::text, v.version, v.created_by FROM ao.workflows w JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.slug='software'`).Scan(&wid, &raw, &ver, &by); err != nil {
		t.Fatal(err)
	}
	aged := regexp.MustCompile(`"kind": ?"(report|screenshot|diff)"`).ReplaceAll(raw, []byte(`"kind": "scope"`))
	g, err := graph.Parse(aged)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `WITH v AS (INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by) VALUES ($1,$2,$3,$4,'aged',$5) RETURNING id)
		UPDATE ao.workflows SET current_version_id=v.id FROM v WHERE ao.workflows.id=$1`, wid, ver+1, aged, g.SHA256, by); err != nil {
		t.Fatal(err)
	}
	_, page := s.get(boss, "/workflows/software")
	if !strings.Contains(page, `is retired: this gate cannot pass until Update from template replaces it`) || !strings.Contains(page, `"retired":true`) {
		t.Fatal("the canvas does not draw the retired kind of the stored version as it opens")
	}
}

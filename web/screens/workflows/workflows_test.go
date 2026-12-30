package workflows_test

import (
	"agent_orchestrator/web/webtest"
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/seed"
	wfsvc "agent_orchestrator/pkg/service/workflows"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/pkg/wfbind"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/workflows"
)

// fakeConnector answers the manifest a full connector gives (the broker's admin client in the product).
type fakeConnector struct{}

func (fakeConnector) Call(ctx context.Context, project, verb string, in any) ([]byte, error) {
	return []byte(`{"verbs":["restore_point","verify","publish","effect_check","restore"]}`), nil
}

type site struct {
	t     *testing.T
	pool  *pgxpool.Pool
	srv   *httptest.Server
	owner int64
	bases map[string]int64 // the version each workflow's canvas was last loaded on: what a save says it edits
}

func newSite(t *testing.T) *site {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	s := &site{t: t, pool: pool, bases: map[string]int64{}}
	for login, role := range map[string]string{"boss": "owner", "guest": "member"} {
		hash, _ := core.HashPassword("a long enough password")
		var id int64
		pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user',$1) RETURNING id`, login).Scan(&id)
		if _, err := pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,$2,$2,$3,$4)`, id, login, role, hash); err != nil {
			t.Fatal(err)
		}
		if role == "owner" {
			s.owner = id
		}
	}
	srv := core.New(pool, 1)
	wfb := wfbind.Binder{DB: pool, Conn: fakeConnector{}}
	workflows.Register(workflows.Deps{Core: srv, Svc: &wfsvc.Service{UoW: wfb.Unit(), Ask: wfb}})
	s.srv = httptest.NewServer(srv.Handler())
	t.Cleanup(s.srv.Close)
	return s
}

func (s *site) client(login string) *http.Client {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := webtest.PostForm(c, s.srv.URL+"/login", url.Values{"login": {login}, "password": {"a long enough password"}})
	if err != nil || resp.StatusCode != 303 {
		s.t.Fatalf("login %s: %v %v", login, resp, err)
	}
	return c
}

func (s *site) do(c *http.Client, method, path, ctype string, body []byte) (int, string) {
	req, _ := http.NewRequest(method, s.srv.URL+path, bytes.NewReader(body))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if method == "POST" {
		req.Header.Set("Origin", s.srv.URL)
	}
	resp, err := c.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (s *site) get(c *http.Client, path string) (int, string) { return s.do(c, "GET", path, "", nil) }
func (s *site) form(c *http.Client, path string, v url.Values) (int, string) {
	return s.do(c, "POST", path, "application/x-www-form-urlencoded", []byte(v.Encode()))
}

type answer struct {
	Findings []graph.Finding
	Bound    []string
	SHA256   string
	Version  int
	Error    string
}

// postGraph sends a graph to validate or save as the canvas does (fetch, JSON), with the version the canvas was loaded on.
func (s *site) postGraph(c *http.Client, slug, what string, g any, note string) (int, answer) {
	b, _ := json.Marshal(map[string]any{"graph": g, "note": note, "base": s.bases[slug]})
	code, body := s.do(c, "POST", "/workflows/"+slug+"/"+what, "application/json", b)
	var a answer
	if err := json.Unmarshal([]byte(body), &a); err != nil && code != 403 {
		s.t.Fatalf("%s %s: not JSON (%d): %s", what, slug, code, body)
	}
	return code, a
}

var (
	graphBlock = regexp.MustCompile(`(?s)<script type="application/json" id="wf-graph">(.*?)</script>`)
	baseAttr   = regexp.MustCompile(`data-base="(\d+)"|name="base" value="(\d+)"`)
)

// baseOf reads the version a page was drawn from (the canvas's data-base, a form's hidden base).
func baseOf(page string) int64 {
	m := baseAttr.FindStringSubmatch(page)
	if m == nil {
		return 0
	}
	n, _ := strconv.ParseInt(m[1]+m[2], 10, 64)
	return n
}

// moves posts a role's ticks as the moves form does, with the base version the form was drawn from.
func (s *site) moves(c *http.Client, slug string, v url.Values) (int, string) {
	_, page := s.get(c, "/workflows/"+slug+"/moves?role="+url.QueryEscape(v.Get("role")))
	v.Set("base", strconv.FormatInt(baseOf(page), 10))
	return s.form(c, "/workflows/"+slug+"/moves", v)
}

// canvasGraph is the graph exactly as the canvas page hands it to canvas.js.
func (s *site) canvasGraph(c *http.Client, slug string) map[string]any {
	code, page := s.get(c, "/workflows/"+slug)
	m := graphBlock.FindStringSubmatch(page)
	if code != 200 || m == nil {
		s.t.Fatalf("canvas of %s: %d, graph block found: %v", slug, code, m != nil)
	}
	s.bases[slug] = baseOf(page)
	var g map[string]any
	if err := json.Unmarshal([]byte(m[1]), &g); err != nil {
		s.t.Fatalf("canvas of %s: the graph block is not JSON: %v", slug, err)
	}
	return g
}

func (s *site) q(sql string, dst any, a ...any) {
	if err := s.pool.QueryRow(context.Background(), sql, a...).Scan(dst); err != nil {
		s.t.Fatalf("%s: %v", sql, err)
	}
}

// canonicalSHA is the hash of a stored version's canonical form (what a no-edit save of it would store).
func (s *site) canonicalSHA(slug string) string {
	var raw string
	s.q(`SELECT v.graph::text FROM ao.workflows w JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.slug=$1`, &raw, slug)
	g, err := graph.Parse([]byte(raw))
	if err != nil {
		s.t.Fatal(err)
	}
	b, _ := g.MarshalIndent()
	g2, _ := graph.Parse(b)
	return g2.SHA256
}

// I8.1 "seeds load", server side: every seed graph goes out in the canvas page's data block and back through validate and save with no edit and is the same graph: the canonical hash is the stored one's, and a save
// of it is refused as "nothing changed" (no new version).
func TestEverySeedGraphRoundTripsThroughTheCanvasPageAndTheSaveHandler(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	rows, _ := s.pool.Query(context.Background(), `SELECT slug FROM ao.workflows ORDER BY slug`)
	var slugs []string
	for rows.Next() {
		var x string
		rows.Scan(&x)
		slugs = append(slugs, x)
	}
	rows.Close()
	if len(slugs) < 6 {
		t.Fatalf("the seed graphs: %v", slugs)
	}
	for _, slug := range slugs {
		g := s.canvasGraph(boss, slug)
		code, a := s.postGraph(boss, slug, "validate", g, "")
		if code != 200 || a.SHA256 != s.canonicalSHA(slug) {
			t.Errorf("%s: validate %d, canonical %s, stored %s (%v)", slug, code, a.SHA256, s.canonicalSHA(slug), a.Error)
		}
		var before int
		s.q(`SELECT count(*) FROM ao.workflow_versions v JOIN ao.workflows w ON w.id=v.workflow_id WHERE w.slug=$1`, &before, slug)
		if code, a := s.postGraph(boss, slug, "save", g, ""); code != 422 || !strings.Contains(a.Error, "Nothing changed") {
			t.Errorf("%s: a save with no edit: %d %q", slug, code, a.Error)
		}
		var after int
		s.q(`SELECT count(*) FROM ao.workflow_versions v JOIN ao.workflows w ON w.id=v.workflow_id WHERE w.slug=$1`, &after, slug)
		if after != before {
			t.Errorf("%s: a refused save wrote a version", slug)
		}
	}
}

func cfgOf(g map[string]any, id string) map[string]any {
	for _, n := range g["nodes"].([]any) {
		if nm := n.(map[string]any); nm["id"] == id {
			return nm["cfg"].(map[string]any)
		}
	}
	panic("no node " + id)
}

// I8.1 "Validate shows findings on nodes", server side: a graph that breaks a rule is refused with the finding carrying its node id (canvas.js draws it there), and nothing is written; a
// member cannot save; the moves grid shows the F9 finding on its cell.
func TestABrokenGraphIsRefusedWithItsFindingsPlacedByNodeID(t *testing.T) {
	s := newSite(t)
	boss, guest := s.client("boss"), s.client("guest")
	g := s.canvasGraph(boss, "skeleton")
	cfgOf(g, "n3")["agent"] = "nobody"
	code, a := s.postGraph(boss, "skeleton", "save", g, "")
	if code != 422 || len(a.Findings) == 0 || a.Findings[0].Node != "n3" || !strings.Contains(a.Findings[0].Text, "does not exist") {
		t.Fatalf("a broken graph: %d %+v", code, a)
	}
	if code, a := s.postGraph(boss, "skeleton", "validate", g, ""); code != 200 || len(a.Findings) == 0 || a.Findings[0].Node != "n3" {
		t.Fatalf("validate places the finding on n3: %d %+v", code, a)
	}
	cfgOf(g, "n3")["agent"] = "engineer"
	cfgOf(g, "n3")["name"] = "Build it"
	if code, _ := s.postGraph(guest, "skeleton", "save", g, ""); code != 403 {
		t.Fatalf("a member cannot save: %d", code)
	}
	var n int
	s.q(`SELECT count(*) FROM ao.workflow_versions v JOIN ao.workflows w ON w.id=v.workflow_id WHERE w.slug='skeleton'`, &n)
	if n != 1 {
		t.Fatalf("refused saves wrote %d versions", n)
	}
	// F9 on the moves grid: an engineer who may place a card from the Backlog into QA skips the Build gate
	code, page := s.moves(boss, "skeleton", url.Values{"role": {"engineer"}, "m": {"build>blocked", "backlog>qa"}})
	if code != 422 || !strings.Contains(page, "workflows-mbad") || !strings.Contains(html.UnescapeString(page), "only the owner may skip a gate") {
		t.Fatalf("the moves grid refuses the skip with words on the cell: %d", code)
	}
	if code, _ := s.moves(guest, "skeleton", url.Values{"role": {"engineer"}, "m": {"build>blocked"}}); code != 403 {
		t.Fatalf("a member cannot change the moves: %d", code)
	}
}

// Q4 (R6-21): the moves grid refuses, at save and in words, a move the engine can never make: Backlog to Done places nothing (a card reaches Done through the stages). The
// check is the engine's own placement rule (graph.Placeable). The same ticks without it save.
func TestTheMovesGridRefusesBacklogToDoneAtSave(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	owner := []string{"backlog>build", "build>backlog", "build>blocked", "qa>backlog", "qa>build", "qa>blocked", "blocked>backlog", "blocked>build", "blocked>qa", "done>backlog"}
	code, page := s.moves(boss, "skeleton", url.Values{"role": {"owner"}, "m": append(append([]string{}, owner...), "backlog>done")})
	if code != 422 || !strings.Contains(page, "workflows-mbad") || !strings.Contains(html.UnescapeString(page), "a card cannot be placed in done from the Backlog") {
		t.Fatalf("Backlog to Done is refused with words on its cell: %d", code)
	}
	var n int
	s.q(`SELECT count(*) FROM ao.workflow_versions v JOIN ao.workflows w ON w.id=v.workflow_id WHERE w.slug='skeleton'`, &n)
	if n != 1 {
		t.Fatalf("a refused save wrote %d versions", n)
	}
	if code, page := s.moves(boss, "skeleton", url.Values{"role": {"owner"}, "m": owner}); code != 303 {
		t.Fatalf("a valid moves table saves: %d %s", code, page)
	}
}

// update confirms Update from template as the page does: the screen for template, then its form with the versions it was drawn on.
func (s *site) update(c *http.Client, project, template string) (int, string) {
	s.t.Helper()
	code, page := s.get(c, "/projects/"+project+"/workflow/update?template="+template)
	if code != 200 {
		s.t.Fatalf("update page %s from %s: %d", project, template, code)
	}
	m := regexp.MustCompile(`name="base" value="(\d+)"><input type="hidden" name="tbase" value="(\d+)"`).FindStringSubmatch(page)
	if m == nil {
		s.t.Fatalf("the update page has no confirm form: %s", page)
	}
	return s.form(c, "/projects/"+project+"/workflow/update", url.Values{"template": {template}, "base": {m[1]}, "tbase": {m[2]}})
}

// I8.2 acceptance, with project-owned workflows (design fn-projenv 11): a template made in the GUI (Duplicate, an edit, a moves change, each a new version) is taken by
// demo with Update from template, switching from skeleton (Q-W2). demo's workflow gets a new version recording the template version; a card placed after it pins that
// version, a card already running keeps its own. /workflows lists templates only, and /projects/demo/workflow opens demo's own. The seed leaves a GUI version of a template.
func TestAWorkflowMadeInTheGUIRunsACardAndARunningCardKeepsItsVersion(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	boss := s.client("boss")
	eng, err := engine.New(s.pool, engine.Deps{}, engine.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var cards []int64
	rows, _ := s.pool.Query(ctx, `SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.slug='demo' ORDER BY c.no`)
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		cards = append(cards, id)
	}
	rows.Close()
	if len(cards) < 2 {
		t.Fatalf("demo has %d sample cards", len(cards))
	}
	place := func(card int64) int64 {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := eng.Place(ctx, tx, card, "build", contract.ActorID(s.owner)); err != nil {
			t.Fatalf("place %d: %v", card, err)
		}
		tx.Commit(ctx)
		var v int64
		s.q(`SELECT workflow_version_id FROM ao.cards WHERE id=$1`, &v, card)
		return v
	}
	running := place(cards[0])
	var own int64
	s.q(`SELECT current_version_id FROM ao.workflows WHERE slug='project-demo'`, &own)
	if running != own {
		t.Fatalf("the running card pins demo's own version %d: %d", own, running)
	}
	_, list := s.get(boss, "/workflows")
	for _, want := range []string{`href="/workflows/project-demo">demo</a>`, `Copied from template skeleton v1`, `href="/workflows/skeleton"`, "does not change existing projects"} {
		if !strings.Contains(list, want) && !strings.Contains(html.UnescapeString(list), want) {
			t.Errorf("/workflows lacks %q", want)
		}
	}
	if code, _ := s.get(boss, "/projects/demo/workflow"); code != 303 { // the project's tab sends to the designer of its own workflow
		t.Fatalf("/projects/demo/workflow redirects to demo's own workflow: %d", code)
	}
	if _, page := s.get(boss, "/workflows/skeleton"); !strings.Contains(page, "does not change existing projects") {
		t.Error("a template's page says what a change there does")
	}
	if code, page := s.get(boss, "/workflows/project-demo"); code != 200 || !strings.Contains(html.UnescapeString(page), "<title>demo's workflow") || strings.Contains(page, "does not change existing projects") {
		t.Fatalf("/workflows/project-demo opens demo's own workflow: %d", code)
	}
	// made in the GUI: duplicate, edit on the canvas, change who may move
	if code, body := s.form(boss, "/workflows/skeleton/duplicate", url.Values{"slug": {"demo-flow"}, "name": {"Demo flow"}}); code != 303 {
		t.Fatalf("duplicate: %d %s", code, body)
	}
	g := s.canvasGraph(boss, "demo-flow")
	cfgOf(g, "n3")["name"] = "Build it"
	if code, a := s.postGraph(boss, "demo-flow", "save", g, "renamed the step"); code != 200 || a.Version != 2 {
		t.Fatalf("save: %d %+v", code, a)
	}
	if code, page := s.moves(boss, "demo-flow", url.Values{"role": {"tester"}, "m": {"qa>build", "qa>blocked", "qa>backlog"}}); code != 303 {
		t.Fatalf("moves: %d %s", code, page)
	}
	var flow int64
	var ver int
	s.q(`SELECT current_version_id FROM ao.workflows WHERE slug='demo-flow'`, &flow)
	s.q(`SELECT version FROM ao.workflow_versions WHERE id=$1`, &ver, flow)
	if ver != 3 {
		t.Fatalf("duplicate, edit, moves: three versions, current %d", ver)
	}
	// demo takes it: Update from template, another template than it came from
	_, page := s.get(boss, "/projects/demo/workflow/update?template=demo-flow")
	page = html.UnescapeString(page)
	if !strings.Contains(page, `name "Do the work" became "Build it"`) || !strings.Contains(page, "None: demo's workflow is still the copy of skeleton v") {
		t.Fatalf("the update page shows the changes and that no own edit is lost: %s", page)
	}
	if code, page := s.update(boss, "demo", "demo-flow"); code != 303 {
		t.Fatalf("update from template: %d %s", code, page)
	}
	var now, from int64
	var note string
	if err := s.pool.QueryRow(context.Background(), `SELECT v.id, v.template_version_id, v.note FROM ao.workflows w JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.slug='project-demo'`).Scan(&now, &from, &note); err != nil {
		t.Fatal(err)
	}
	if from != flow || note != "from template demo-flow v3" {
		t.Fatalf("demo's new version records demo-flow v3 (%d): %d %q", flow, from, note)
	}
	if code, a := s.postGraph(boss, "project-demo", "validate", s.canvasGraph(boss, "project-demo"), ""); code != 200 || len(a.Findings) != 0 || len(a.Bound) != 1 || a.Bound[0] != "demo" {
		t.Fatalf("demo's workflow passes Validate and Bind for demo alone: %d %+v", code, a)
	}
	placed := place(cards[1])
	var held int64
	s.q(`SELECT workflow_version_id FROM ao.cards WHERE id=$1`, &held, cards[0])
	if placed != now || held != own {
		t.Fatalf("the new card pins demo's v2 (%d): %d; the running card keeps v1 (%d): %d", now, placed, own, held)
	}
	var hist int
	s.q(`SELECT count(*) FROM ao.history WHERE actor_id=$1 AND action IN ('workflow.duplicated','workflow.saved','workflow.moves','workflow.from_template')`, &hist, s.owner)
	if hist != 4 {
		t.Fatalf("every write leaves a history row with who: %d", hist)
	}
	// the versions tab says what changed, in words
	_, page = s.get(boss, "/workflows/demo-flow/versions?a=1&b=3")
	page = html.UnescapeString(page)
	for _, want := range []string{`name "Do the work" became "Build it"`, "tester may now move qa > backlog"} {
		if !strings.Contains(page, want) {
			t.Errorf("the diff says %q", want)
		}
	}
	// the seed leaves a GUI save: save skeleton in the designer, re-seed, still current
	sg := s.canvasGraph(boss, "skeleton")
	cfgOf(sg, "n6")["name"] = "Check it"
	if code, a := s.postGraph(boss, "skeleton", "save", sg, ""); code != 200 {
		t.Fatalf("save skeleton: %d %+v", code, a)
	}
	var gui, after int64
	s.q(`SELECT current_version_id FROM ao.workflows WHERE slug='skeleton'`, &gui)
	if _, err := seed.Apply(ctx, s.pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	s.q(`SELECT current_version_id FROM ao.workflows WHERE slug='skeleton'`, &after)
	if after != gui {
		t.Fatalf("a re-seed reverted the designer's version %d to %d", gui, after)
	}
}

// Update from template is refused in words when a card works in a stage the template lacks, or when the template was saved after the screen was drawn; the screen
// names the project's own edits the replace loses (Q-W1) and the badge says the template is newer; a member cannot update; a refused update changes nothing.
func TestUpdateFromTemplateIsRefusedInWords(t *testing.T) {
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
	if code, _ := s.form(boss, "/workflows/skeleton/duplicate", url.Values{"slug": {"make-flow"}}); code != 303 {
		t.Fatal("duplicate")
	}
	g := s.canvasGraph(boss, "make-flow")
	cfgOf(g, "n2")["key"] = "make" // Build is now Make: the placed card's stage is gone
	var moves map[string][][2]string
	b, _ := json.Marshal(g["moves"])
	json.Unmarshal(b, &moves)
	for r, l := range moves {
		for i := range l {
			for j := range l[i] {
				if l[i][j] == "build" {
					l[i][j] = "make"
				}
			}
		}
		moves[r] = l
	}
	g["moves"] = moves
	if code, a := s.postGraph(boss, "make-flow", "save", g, ""); code != 200 {
		t.Fatalf("save: %d %+v", code, a)
	}
	var before int64
	s.q(`SELECT current_version_id FROM ao.workflows WHERE slug='project-demo'`, &before)
	if code, page := s.update(boss, "demo", "make-flow"); code != 422 || !strings.Contains(page, "DEMO-1") || !strings.Contains(page, "build") {
		t.Fatalf("a card in Build refuses an update to a template without build: %d", code)
	}
	// second edits its own workflow; the update screen names that edit as lost
	sg := s.canvasGraph(boss, "project-second")
	cfgOf(sg, "n3")["name"] = "Second's own step"
	if code, a := s.postGraph(boss, "project-second", "save", sg, ""); code != 200 {
		t.Fatalf("save second's own: %d %+v", code, a)
	}
	_, page := s.get(boss, "/projects/second/workflow/update")
	if page = html.UnescapeString(page); !strings.Contains(page, `id="up-lost"`) || !strings.Contains(page, "Second's own step") {
		t.Fatalf("the update screen names second's own edit as lost: %s", page)
	}
	// stale: the template is saved after the screen was drawn
	_, page = s.get(boss, "/projects/second/workflow/update?template=skeleton")
	m := regexp.MustCompile(`name="base" value="(\d+)"><input type="hidden" name="tbase" value="(\d+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no confirm form")
	}
	kg := s.canvasGraph(boss, "skeleton")
	cfgOf(kg, "n6")["name"] = "Check it"
	if code, a := s.postGraph(boss, "skeleton", "save", kg, ""); code != 200 {
		t.Fatalf("save skeleton: %d %+v", code, a)
	}
	if code, page := s.form(boss, "/projects/second/workflow/update", url.Values{"template": {"skeleton"}, "base": {m[1]}, "tbase": {m[2]}}); code != 422 || !strings.Contains(page, "is at version") {
		t.Fatalf("an update confirmed on an older template version is refused: %d", code)
	}
	if _, page := s.get(boss, "/workflows/project-second"); !strings.Contains(page, `id="wf-tpl-newer"`) {
		t.Error("second's workflow page says the template has a newer version")
	}
	if code, _ := s.form(guest, "/projects/second/workflow/update", url.Values{"template": {"skeleton"}, "base": {m[1]}, "tbase": {m[2]}}); code != 403 {
		t.Fatalf("a member cannot update: %d", code)
	}
	var after int64
	s.q(`SELECT current_version_id FROM ao.workflows WHERE slug='project-demo'`, &after)
	if after != before {
		t.Fatalf("a refused update changed demo's workflow: %d -> %d", before, after)
	}
}

// stageOf is the workflow as the board would read it: the graph stored as the slug's current version.
func (s *site) storedGraph(slug string) *graph.Graph {
	var raw string
	s.q(`SELECT v.graph::text FROM ao.workflows w JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.slug=$1`, &raw, slug)
	g, err := graph.Parse([]byte(raw))
	if err != nil {
		s.t.Fatal(err)
	}
	return g
}

var (
	colStart = regexp.MustCompile(`data-col="([^"]*)"`)
	stepTag  = regexp.MustCompile(`data-step="([^"]*)" data-agent="([^"]*)" data-mode="([^"]*)"`)
)

// The board preview (structure-2026-11-27, "Workflow -> board, visible"): a workflow page, template or a project's own copy, draws the board the workflow makes from the same Stages() the
// board reads: the columns in order, the gate badge on each column that has a gate, and the agents of the steps in it with their mode.
func TestTheBoardPreviewDrawsStagesInOrderWithGatesAndStepAgents(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	var slugs []string
	rows, _ := s.pool.Query(context.Background(), `SELECT slug FROM ao.workflows ORDER BY slug`)
	for rows.Next() {
		var x string
		rows.Scan(&x)
		slugs = append(slugs, x)
	}
	rows.Close()
	sawGate, sawStep, sawProject := false, false, false
	for _, slug := range slugs {
		code, page := s.get(boss, "/workflows/"+slug+"/board")
		if code != 200 {
			t.Fatalf("%s board preview: %d", slug, code)
		}
		g := s.storedGraph(slug)
		var kind string
		s.q(`SELECT kind FROM ao.workflows WHERE slug=$1`, &kind, slug)
		sawProject = sawProject || kind == "project"
		idx := colStart.FindAllStringSubmatchIndex(page, -1)
		stages := g.Stages()
		if len(idx) != len(stages) {
			t.Fatalf("%s: %d columns drawn, Stages() has %d", slug, len(idx), len(stages))
		}
		for i, st := range stages {
			end := len(page)
			if i+1 < len(idx) {
				end = idx[i+1][0]
			}
			col := page[idx[i][0]:end]
			if got := page[idx[i][2]:idx[i][3]]; got != st.Key {
				t.Errorf("%s: column %d is %q, Stages() says %q", slug, i, got, st.Key)
			}
			gk, _ := g.StageGate(st)
			if has := strings.Contains(col, `data-gate="`+st.Key+`"`); has != (gk != "") {
				t.Errorf("%s/%s: gate badge drawn %v, stage gate %q", slug, st.Key, has, gk)
			}
			sawGate = sawGate || gk != ""
			var want []string
			for _, n := range g.StageSteps(st) {
				want = append(want, n.ID+"|"+n.Cfg.Agent+"|"+n.Cfg.Mode)
			}
			var got []string
			for _, m := range stepTag.FindAllStringSubmatch(col, -1) {
				got = append(got, m[1]+"|"+m[2]+"|"+m[3])
			}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("%s/%s: steps drawn %v, graph has %v", slug, st.Key, got, want)
			}
			sawStep = sawStep || len(want) > 0
		}
	}
	if !sawGate || !sawStep || !sawProject {
		t.Errorf("the seeds proved too little: a gate %v, a step %v, a project copy %v", sawGate, sawStep, sawProject)
	}
	if code, _ := s.get(boss, "/workflows/no-such-workflow/board"); code == 200 {
		t.Errorf("a board preview of a workflow that does not exist: %d", code)
	}
}

// A project's own copy is listed by its project, never among the templates and never as a choice of New workflow's Start from.
func TestProjectCopiesAreNotTemplates(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	var copies []string
	rows, _ := s.pool.Query(context.Background(), `SELECT slug FROM ao.workflows WHERE kind='project'`)
	for rows.Next() {
		var x string
		rows.Scan(&x)
		copies = append(copies, x)
	}
	rows.Close()
	if len(copies) == 0 {
		t.Fatal("the seed has no project copy to leave out")
	}
	code, page := s.get(boss, "/workflows")
	own, templates, found := strings.Cut(page, `id="wf-t"`)
	if code != 200 || !found {
		t.Fatalf("the list: %d", code)
	}
	for _, slug := range copies {
		if strings.HasPrefix(slug, "project-") && slug != "project-ao" && !strings.Contains(own, `"/workflows/`+slug+`"`) {
			t.Errorf("the projects' group lacks %s", slug)
		}
		if strings.Contains(templates, `"/workflows/`+slug+`"`) || strings.Contains(templates, `value="`+slug+`"`) {
			t.Errorf("the templates show project copy %s", slug)
		}
	}
}

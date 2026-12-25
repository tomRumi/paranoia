package work

import (
	"agent_orchestrator/web/webtest"
	"context"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
)

// fn-cardview: status and decisions at a glance. One source for "waits on the owner" (ownerOpen): the board counter, the filter, the tile link and the card page all read it.

func waitsWorld(t *testing.T) (context.Context, *pgxpool.Pool, *http.Client, string) {
	t.Helper()
	return waitsWorldWith(t, false)
}

// waitsWorldWith is waitsWorld; withEngine also gives the screens a tick engine (not running), so the commands that go through it (move, gate, rerun, cancel...) are answered as in production.
func waitsWorldWith(t *testing.T, withEngine bool) (context.Context, *pgxpool.Pool, *http.Client, string) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hd := t.TempDir()
	os.WriteFile(filepath.Join(hd, "run"), []byte("#!/bin/sh\n"), 0o755)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: hd, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	hash, _ := core.HashPassword("a long enough password")
	var owner int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id`).Scan(&owner)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,'boss','boss','owner',$2)`, owner, hash); err != nil {
		t.Fatal(err)
	}
	srv := core.New(pool, 1)
	d := Deps{Core: srv, DB: pool, Cards: &store.Cards{DB: pool}}
	if withEngine {
		en, err := engine.New(pool, engine.Deps{Launcher: fakes.New(), Evidence: evidence.Checker{}, Notify: store.Notifier{}}, engine.Config{})
		if err != nil {
			t.Fatal(err)
		}
		d.Eng = en
	}
	Register(d)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {"boss"}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v %v", resp, err)
	}
	return ctx, pool, c, ts.URL
}

// waitCard makes a card in Build in the given state, with an open Inbox item of the given kind (kind "" = none).
func waitCard(t *testing.T, ctx context.Context, pool *pgxpool.Pool, title, state, detail, kind, body string) (key string, item int64) {
	t.Helper()
	return waitCardIn(t, ctx, pool, "demo", title, state, detail, kind, body)
}

// waitCardIn is waitCard in the project of the given slug (the key it returns carries that project's prefix).
func waitCardIn(t *testing.T, ctx context.Context, pool *pgxpool.Pool, slug, title, state, detail, kind, body string) (key string, item int64) {
	t.Helper()
	var id int64
	var no int
	var prefix string
	if err := pool.QueryRow(ctx, `WITH n AS (UPDATE ao.projects SET next_card_no=next_card_no+1 WHERE slug=$2 RETURNING id, prefix, next_card_no-1 AS no)
		INSERT INTO ao.cards(project_id,no,title,stage_key,created_by) SELECT id,no,$1,'build',(SELECT id FROM ao.actors WHERE name='boss') FROM n RETURNING id, no, (SELECT prefix FROM n)`, title, slug).Scan(&id, &no, &prefix); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET state=$2, state_detail=$3, blocked_tag=CASE WHEN $2='blocked' THEN 'OWNER' END WHERE id=$1`, id, state, detail); err != nil {
		t.Fatal(err)
	}
	if kind != "" {
		if err := pool.QueryRow(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,body) VALUES ($1,$2,$3,(SELECT id FROM ao.actors WHERE name='boss'),$4,$5) RETURNING id`,
			fmt.Sprintf("t:%d:%s", id, kind), kind, id, title, body).Scan(&item); err != nil {
			t.Fatal(err)
		}
	}
	return fmt.Sprintf("%s-%d", prefix, no), item
}

// extraItem files one more open Inbox item on a card (kind "decision" or "approval") beside the card's first.
func extraItem(t *testing.T, ctx context.Context, pool *pgxpool.Pool, key, kind string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title) SELECT $2||':'||c.id||':x',$2,c.id,(SELECT id FROM ao.actors WHERE name='boss'),'second '||$2
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1`, key, kind); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, c *http.Client, u string) string {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET %s: %v %v", u, resp, err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return string(b)
}

// tile cuts one card's tile out of the board page.
func tile(page, key string) string {
	i := strings.Index(page, `data-card="`+key+`"`)
	if i < 0 {
		return ""
	}
	rest := page[i:]
	if j := strings.Index(rest, "</article>"); j >= 0 {
		return rest[:j]
	}
	return rest
}

func TestWaitingOnMeCountsEveryOwnerItemAndTheTileLinksToIt(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	gate, gateItem := waitCard(t, ctx, pool, "gate card", "waiting_gate", "Waiting for you: Approve the work", "approval", "")
	ask, askItem := waitCard(t, ctx, pool, "ask card", "waiting_owner", "Waiting for you: which URLs?", "question", "Which URLs?\nSecond line of the full question, past the first line.")
	dec, decItem := waitCard(t, ctx, pool, "decision card", "blocked", "Live check failed", "decision", "")
	fail, _ := waitCard(t, ctx, pool, "failure card", "blocked", "no route", "failure", "")
	run, _ := waitCard(t, ctx, pool, "running card", "running", "writing", "", "")

	board := get(t, c, base+"/board/demo")
	m := regexp.MustCompile(`Waiting on me <span class="badge rounded-pill text-bg-secondary n">(\d+)</span>`).FindStringSubmatch(board)
	if m == nil || m[1] != "3" {
		t.Errorf("Waiting on me counts %v, want 3 (a gate, an agent question, an engine decision; not the failure notice, not the running card)", m)
	}
	for _, c := range []struct {
		key  string
		item int64
		verb string
	}{{gate, gateItem, "Decide"}, {ask, askItem, "Answer"}, {dec, decItem, "Decide"}} {
		tl := tile(board, c.key)
		if !strings.Contains(tl, fmt.Sprintf(`href="/inbox/%d">%s</a>`, c.item, c.verb)) {
			t.Errorf("tile of %s lacks the %s link to Inbox %d:\n%s", c.key, c.verb, c.item, tl)
		}
	}
	for _, k := range []string{fail, run} {
		if strings.Contains(tile(board, k), `class="btn btn-sm btn-primary decide"`) {
			t.Errorf("tile of %s has a Decide/Answer link but nothing waits on the owner", k)
		}
	}
	filtered := get(t, c, base+"/board/demo?scope=waiting")
	for _, k := range []string{gate, ask, dec} {
		if tile(filtered, k) == "" {
			t.Errorf("the Waiting on me filter lacks %s", k)
		}
	}
	for _, k := range []string{fail, run} {
		if tile(filtered, k) != "" {
			t.Errorf("the Waiting on me filter shows %s, which waits on nobody", k)
		}
	}
	// the Inbox lists the same three (and the failure notice, which is not a decision)
	inbox := get(t, c, base+"/inbox")
	for _, id := range []int64{gateItem, askItem, decItem} {
		if !strings.Contains(inbox, fmt.Sprintf(`data-item="%d"`, id)) {
			t.Errorf("Inbox does not list item %d that the board counts", id)
		}
	}
	// the sidebar says what it counts: the Inbox total (4 open, the failure notice included) and, beside it, the 3 that wait on the owner
	if !strings.Contains(inbox, `data-ct="inbox">4</span>`) || !strings.Contains(inbox, `data-ct-decide="inbox"`) || !strings.Contains(inbox, ">3 decide<") {
		t.Errorf("the sidebar does not show 4 open and 3 to decide")
	}
	// the tile says the step and why, in one line
	if d := tile(board, ask); !strings.Contains(d, "Waiting for you: which URLs?") {
		t.Errorf("tile of the parked card does not say why and on whom:\n%s", d)
	}
	// the card page links to its open item and shows the whole question
	page := get(t, c, base+"/card/"+ask)
	for _, want := range []string{fmt.Sprintf(`href="/inbox/%d"`, askItem), "Second line of the full question, past the first line.", `id="owner-waits"`} {
		if !strings.Contains(page, want) {
			t.Errorf("card page of %s lacks %q", ask, want)
		}
	}
	if p := get(t, c, base+"/card/"+run); strings.Contains(p, `id="owner-waits"`) {
		t.Errorf("a card that waits on nobody draws the waiting box")
	}
}

// Defect 5: identical system rows in a row fold into one that says how many and when the last was; rows of people, and rows that differ, stay.
func TestRepeatedSystemRowsCollapse(t *testing.T) {
	at := time.Date(2026, 11, 12, 12, 40, 0, 0, time.UTC)
	sys := func(id int64, text string) actVM {
		return actVM{ID: id, Kind: "infra", Who: "system", Text: text, System: true, Last: fmt.Sprint(id)}
	}
	rows := []actVM{sys(1, "retry"), sys(2, "retry"), sys(3, "retry"), {ID: 4, Kind: "comment", Who: "boss", Text: "retry"}, sys(5, "retry"), sys(6, "other"), {ID: 7, Kind: "comment", Who: "boss", Text: "a", at: at}, {ID: 8, Kind: "comment", Who: "boss", Text: "a"}}
	got := collapseRepeats(rows)
	var shape []string
	for _, g := range got {
		shape = append(shape, fmt.Sprintf("%d×%d", g.ID, g.N))
	}
	if want := "1×3 4×1 5×1 6×1 7×1 8×1"; strings.Join(shape, " ") != want {
		t.Errorf("collapsed to %v, want %s", shape, want)
	}
	if got[0].Last != "3" {
		t.Errorf("the folded row names the last one's time: %q", got[0].Last)
	}
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(funcs()).ParseFS(tplFS, "templates/*.html"))
	if h := string(w.render("activity_row", got[0])); !strings.Contains(h, "×3, last 3") {
		t.Errorf("the folded row does not show its count:\n%s", h)
	}
}

// Defect 6: ask_owner admits a card that is `starting` or `running`; the rule that closes the question when the card leaves must watch both.
func TestAQuestionAskedWhileStartingIsClosedWhenTheCardLeaves(t *testing.T) {
	ctx, pool, _, _ := waitsWorld(t)
	for _, to := range []string{"blocked", "ready"} {
		key, item := waitCard(t, ctx, pool, "asker "+to, "starting", "", "question", "q?")
		_ = key
		if _, err := pool.Exec(ctx, `UPDATE ao.cards SET state=$2, blocked_tag=CASE WHEN $2='blocked' THEN 'INFRA' END WHERE id=(SELECT card_id FROM ao.inbox_items WHERE id=$1)`, item, to); err != nil {
			t.Fatal(err)
		}
		var st string
		pool.QueryRow(ctx, `SELECT status FROM ao.inbox_items WHERE id=$1`, item).Scan(&st)
		if st != "archived" {
			t.Errorf("a question asked at `starting` stays %q after the card went to %s", st, to)
		}
	}
}

// Fix round: the numbers say what they count. Two items on one card and one in another project: the pill counts CARDS of this project, the sidebar counts ITEMS everywhere. A question is
// counted and linked only once its card waits for the owner; an item with no card is named in the strip; a member sees none of it.
func TestWaitCountsOneSourceEverywhere(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	a, _ := waitCard(t, ctx, pool, "two items", "waiting_gate", "Waiting for you: Approve", "approval", "")
	extraItem(t, ctx, pool, a, "decision")
	b, bItem := waitCard(t, ctx, pool, "parked asker", "waiting_owner", "Waiting for you: q", "question", "which?")
	run, runItem := waitCard(t, ctx, pool, "still asking", "running", "writing", "question", "full question text of the still-running asker")
	other, otherItem := waitCardIn(t, ctx, pool, "second", "other project", "waiting_gate", "Waiting for you: Approve", "approval", "")
	var orphan int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,body) VALUES ('t:orphan','question',NULL,(SELECT id FROM ao.actors WHERE name='boss'),'card-less question','q') RETURNING id`).Scan(&orphan); err != nil {
		t.Fatal(err)
	}
	board := get(t, c, base+"/board/demo")
	if m := regexp.MustCompile(`Waiting on me <span class="badge rounded-pill text-bg-secondary n">(\d+)</span>`).FindStringSubmatch(board); m == nil || m[1] != "2" {
		t.Errorf("the pill counts %v, want 2 cards of this project (the two-item card counts once; the still-working asker and the other project's card do not)", m)
	}
	// the sidebar: 6 open items everywhere (2+1+1+1+1), 4 of them to decide (the still-working and the card-less question are open but wait on nobody)
	if !strings.Contains(board, `data-ct="inbox">6</span>`) || !strings.Contains(board, ">4 decide<") {
		t.Errorf("the sidebar does not say 6 open and 4 to decide")
	}
	if tl := tile(board, run); strings.Contains(tl, "decide") {
		t.Errorf("a card whose agent is still working has an Answer link:\n%s", tl)
	}
	if !strings.Contains(tile(board, b), fmt.Sprintf(`href="/inbox/%d">Answer`, bItem)) {
		t.Errorf("the parked asker lacks its Answer link")
	}
	strip := board[strings.Index(board, `id="elsewhere"`):]
	strip = strip[:strings.Index(strip, "</div></div>")]
	for _, want := range []string{fmt.Sprintf(`href="/inbox/%d">Decide %s`, otherItem, other), `Question with no card (cannot be answered in the app yet): card-less question`} {
		if !strings.Contains(strip, want) {
			t.Errorf("the strip lacks %q:\n%s", want, strip)
		}
	}
	if strings.Contains(strip, fmt.Sprintf("/inbox/%d\"", orphan)) {
		t.Errorf("the card-less question is linked, but its item cannot be answered")
	}
	if strings.Contains(strip, fmt.Sprintf("/inbox/%d\"", runItem)) {
		t.Errorf("the strip names the still-working question")
	}
	page := get(t, c, base+"/card/"+run)
	if !strings.Contains(page, "Asked, still working: ") || strings.Contains(page, fmt.Sprintf(`href="/inbox/%d"`, runItem)) {
		t.Errorf("the still-working card page must say so and carry no button")
	}
	_ = a
}

// The strip names five and counts the rest, linking to the Inbox.
func TestStripCapsAtFiveAndSaysHowManyMore(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	for i := 0; i < 8; i++ {
		waitCardIn(t, ctx, pool, "second", fmt.Sprintf("other %d", i), "waiting_gate", "Waiting for you: Approve", "approval", "")
	}
	board := get(t, c, base+"/board/demo")
	if n := strings.Count(board, `class="btn btn-sm btn-primary decide"`); n != 5 || !strings.Contains(board, `href="/inbox">+3 more in the Inbox</a>`) {
		t.Errorf("the strip names %d (want 5) or lacks \"+3 more\"", n)
	}
}

// A member sees the board, not what waits on the owner: no Decide buttons, no Waiting on me pill, no other project's keys.
func TestMemberSeesNoDecisions(t *testing.T) {
	ctx, pool, _, base := waitsWorld(t)
	waitCard(t, ctx, pool, "gate", "waiting_gate", "Waiting for you: Approve", "approval", "")
	other, _ := waitCardIn(t, ctx, pool, "second", "other", "waiting_gate", "Waiting for you: Approve", "approval", "")
	hash, _ := core.HashPassword("a long enough password")
	var id int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','mia') RETURNING id`).Scan(&id)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,'mia','mia','member',$2)`, id, hash); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	m := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := webtest.PostForm(m, base+"/login", url.Values{"login": {"mia"}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v %v", resp, err)
	}
	board := get(t, m, base+"/board/demo?scope=waiting")
	for _, bad := range []string{"decide", "Waiting on me", other} {
		if strings.Contains(board, bad) {
			t.Errorf("a member's board contains %q", bad)
		}
	}
}

// A question asked while the card is `starting` survives the card becoming `running` on the same node (the same run goes on): only leaving the run closes it.
func TestAQuestionSurvivesStartingToRunning(t *testing.T) {
	ctx, pool, _, _ := waitsWorld(t)
	_, item := waitCard(t, ctx, pool, "asker", "starting", "", "question", "q?")
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET state='running' WHERE id=(SELECT card_id FROM ao.inbox_items WHERE id=$1)`, item); err != nil {
		t.Fatal(err)
	}
	var st string
	pool.QueryRow(ctx, `SELECT status FROM ao.inbox_items WHERE id=$1`, item).Scan(&st)
	if st != "open" {
		t.Errorf("the question is %q after starting -> running on the same node, want open", st)
	}
}

// The pills and the strip render as out-of-band swaps for the live push, and the strip stays in the page (hidden) when empty so that a later push finds it.
func TestPillsAndStripRenderForThePush(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(funcs()).ParseFS(tplFS, "templates/*.html"))
	vm := &boardVM{Slug: "demo", Pills: []pill{{"all", "All", "/board/demo", 3, true}}, OOB: true}
	if h := string(w.render("strip", vm)); !strings.Contains(h, `id="elsewhere"`) || !strings.Contains(h, `hx-swap-oob="true"`) || !strings.Contains(h, "hidden") {
		t.Errorf("an empty strip must be a hidden, swappable element: %s", h)
	}
	vm.Elsewhere, vm.More = []elsewhere{{"/inbox/9", "Answer: q"}}, 2
	if h := string(w.render("strip", vm)); !strings.Contains(h, `href="/inbox/9">Answer: q`) || !strings.Contains(h, "+2 more in the Inbox") {
		t.Errorf("strip: %s", h)
	}
	if h := string(w.render("pills", vm)); !strings.Contains(h, `id="pills"`) || !strings.Contains(h, `hx-swap-oob="true"`) {
		t.Errorf("pills: %s", h)
	}
	vm.OOB = false
	if h := string(w.render("pills", vm)); strings.Contains(h, "hx-swap-oob") {
		t.Errorf("the page render must not carry the swap attribute: %s", h)
	}
}

// fn-tile D6: a Blocked tile says where to click (INFRA: the project's Settings; any other block: the card) and carries the Re-run of the card page; the card page links to its open failure item, which links back.
func TestBlockedTileHasWhereToClickAndReRun(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	own, _ := waitCard(t, ctx, pool, "owner block", "blocked", "Parked on purpose", "", "")
	infra, _ := waitCard(t, ctx, pool, "infra block", "blocked", "MCP server target refused the credential. Check the secret, then Re-run.", "failure", "")
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET blocked_tag='INFRA' WHERE (SELECT prefix FROM ao.projects WHERE id=project_id)||'-'||no=$1`, infra); err != nil {
		t.Fatal(err)
	}
	board := get(t, c, base+"/board/demo")
	for _, k := range []string{own, infra} {
		if tl := tile(board, k); !strings.Contains(tl, `action="/cards/`+k+`/rerun"`) || !strings.Contains(tl, ">Re-run</button>") {
			t.Errorf("tile of %s has no Re-run:\n%s", k, tl)
		}
	}
	if tl := tile(board, infra); !strings.Contains(tl, `href="/projects/demo/environment/plan"`) { // the one default link of a stop, the same as the card's (defaultFix)
		t.Errorf("INFRA tile does not link to what each run gets:\n%s", tl)
	}
	if tl := tile(board, own); !strings.Contains(tl, `class="btn btn-sm btn-outline-secondary fix" href="/card/`+own+`"`) {
		t.Errorf("owner-block tile does not link to its card:\n%s", tl)
	}
	var item int64
	pool.QueryRow(ctx, `SELECT id FROM ao.inbox_items WHERE kind='failure' AND card_id=(SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1)`, infra).Scan(&item)
	if pg := get(t, c, base+"/card/"+infra); !strings.Contains(pg, fmt.Sprintf(`href="/inbox/%d"`, item)) {
		t.Errorf("card page of %s does not link to its failure item %d", infra, item)
	}
	if pg := get(t, c, base+fmt.Sprintf("/inbox/%d", item)); !strings.Contains(pg, `href="/card/`+infra+`"`) {
		t.Errorf("the failure item does not link back to %s", infra)
	}
}

// The wake-on-answer ruling was kept out of this release (fn-r5b): the owner's answer to an agent's question on a Blocked card is recorded and the card stays Blocked until Re-run. The tile says so, beside
// Re-run, from the card's choice Decisions: one decided since the card last blocked. Not for an open question, not for an answer older than the block.
func TestABlockedTileSaysTheAnswerIsRecordedBesideReRun(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	answered, _ := waitCard(t, ctx, pool, "answered", "blocked", "The agent asked", "", "")
	open, _ := waitCard(t, ctx, pool, "open question", "blocked", "The agent asked", "", "")
	stale, _ := waitCard(t, ctx, pool, "stale answer", "blocked", "The agent asked", "", "")
	cardOf := `(SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1)`
	dec := func(key, status string, decidedAgo string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,options,status,chosen,raised_by,decided_at) SELECT 'tile-'||$1||$2, c.project_id, c.id, 'choice', 'Proceed?', '["a","b"]', $2, CASE WHEN $2='decided' THEN 'a' END, (SELECT min(id) FROM ao.actors), CASE WHEN $2='decided' THEN now() - $3::interval END FROM ao.cards c WHERE c.id=`+cardOf, key, status, decidedAgo); err != nil {
			t.Fatal(err)
		}
	}
	block := func(key, ago string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO ao.history(at,actor_id,kind,action,project_id,card_id,summary) SELECT now() - $2::interval, (SELECT min(id) FROM ao.actors), 'card', 'card.blocked', c.project_id, c.id, 'blocked' FROM ao.cards c WHERE c.id=`+cardOf, key, ago); err != nil {
			t.Fatal(err)
		}
	}
	block(answered, "10 minutes")
	dec(answered, "decided", "1 minute") // answered after the block
	block(open, "10 minutes")
	dec(open, "waiting", "0") // asked, not answered
	block(stale, "1 minute")  // blocked again since the answer
	dec(stale, "decided", "10 minutes")
	board := get(t, c, base+"/board/demo")
	const line = "Answer recorded — press Re-run to continue"
	if tl := tile(board, answered); !strings.Contains(tl, line) || !strings.Contains(tl, ">Re-run</button>") {
		t.Errorf("a Blocked tile whose question was answered says so, beside Re-run:\n%s", tl)
	}
	for _, k := range []string{open, stale} {
		if tl := tile(board, k); strings.Contains(tl, "Answer recorded") {
			t.Errorf("tile of %s says an answer is recorded, but none is on record since it blocked:\n%s", k, tl)
		}
	}
}

// fn-ui1: the sidebar's "N decide" and Decisions > Waiting for you are one list. Live, the Inbox said "2 decide" (two agent questions on cards waiting for the owner) while the Decisions page,
// which read only Decision rows, showed none. Both read ownerOpen now: a gate approval, a question that can be answered, and a Decision all appear; a question whose agent still works,
// a card-less question and a decided Decision do not.
func TestTheSidebarDecideCountIsTheDecisionsWaitingList(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	waitCard(t, ctx, pool, "parked asker one", "waiting_owner", "Waiting for you: q1", "question", "first?")
	waitCard(t, ctx, pool, "parked asker two", "waiting_owner", "Waiting for you: q2", "question", "second?")
	waitCard(t, ctx, pool, "still asking", "running", "writing", "question", "asked while working")
	waitCard(t, ctx, pool, "gate", "waiting_gate", "Waiting for you: Approve", "approval", "")
	dec, decItem := waitCard(t, ctx, pool, "engine decision", "blocked", "Waiting for you: choose", "decision", "")
	var decID int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,options,status,raised_by) SELECT 'ui1-open', c.project_id, c.id, 'choice', 'Which way?', '["a","b"]', 'waiting', (SELECT min(id) FROM ao.actors)
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1 RETURNING id`, dec).Scan(&decID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.inbox_items SET decision_id=$1 WHERE id=$2`, decID, decItem); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,options,status,chosen,raised_by,decided_at) SELECT 'ui1-done', c.project_id, c.id, 'choice', 'Old?', '["a","b"]', 'decided', 'a', (SELECT min(id) FROM ao.actors), now()
		FROM ao.cards c WHERE c.id=(SELECT max(id) FROM ao.cards)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,body) VALUES ('ui1:orphan','question',NULL,(SELECT id FROM ao.actors WHERE name='boss'),'card-less','q')`); err != nil {
		t.Fatal(err)
	}
	page := get(t, c, base+"/decisions")
	m := regexp.MustCompile(`data-ct-decide="inbox"[^>]*>(\d+) decide<`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("the sidebar has no decide count:\n%s", page[:min(len(page), 3000)])
	}
	listed := strings.Count(page, `<tr data-dec=`)
	if m[1] != "4" || listed != 4 {
		t.Errorf("the sidebar says %s to decide and Waiting for you lists %d, want 4 and 4 (two parked questions, the gate, the Decision)", m[1], listed)
	}
	if !strings.Contains(page, "Which way?") || strings.Contains(page, "Old?") || strings.Contains(page, "card-less") || strings.Contains(page, "asked while working") {
		t.Errorf("Waiting for you lists the wrong items:\n%s", page)
	}
}

// The review of PR #48 (finding 1): an INFRA block whose finding named the page that fixes it (a missing box image: the Health page's Box images) links there, on the board's tile
// and on the card page, in place of the project's Settings; an INFRA block that named none keeps the Settings link.
func TestABlockedTileLinksToThePageItsFindingNamed(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	img, _ := waitCard(t, ctx, pool, "no git helper", "blocked", "The image localhost/ao-tools-build:1 is not built on this machine. Build it on the Health page, under Box images, then Re-run.", "", "")
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET blocked_tag='INFRA', blocked_fix='{"href":"/health#box-images","label":"Open Box images"}' WHERE (SELECT prefix FROM ao.projects WHERE id=project_id)||'-'||no=$1`, img); err != nil {
		t.Fatal(err)
	}
	board := get(t, c, base+"/board/demo")
	if tl := tile(board, img); !strings.Contains(tl, `class="btn btn-sm btn-outline-secondary fix" href="/health#box-images">Open Box images</a>`) || strings.Contains(tl, "/projects/demo/settings") {
		t.Errorf("the tile does not link to the page its finding named:\n%s", tl)
	}
	pg := get(t, c, base+"/card/"+img)
	if !strings.Contains(pg, `id="blocked-fix" href="/health#box-images">Open Box images</a>`) {
		t.Errorf("the card page does not link to the page its finding named")
	}
	savePages(t, c, base, map[string]string{"board-blocked.html": board, "card-blocked.html": pg})
}

// savePages writes pages and the static files they name to AO_RENDER_OUT (unset: nothing), for a look in a browser served from that directory.
func savePages(t *testing.T, c *http.Client, base string, pages map[string]string) {
	dir := os.Getenv("AO_RENDER_OUT")
	if dir == "" {
		return
	}
	for name, body := range pages {
		os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644)
		for _, m := range regexp.MustCompile(`(?:href|src)="(/static/[^"?]+)`).FindAllStringSubmatch(body, -1) {
			os.MkdirAll(filepath.Join(dir, filepath.Dir(m[1])), 0o755)
			os.WriteFile(filepath.Join(dir, m[1]), []byte(get(t, c, base+m[1])), 0o644)
		}
	}
}

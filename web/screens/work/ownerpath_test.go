package work

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/graph"
)

// Bundle S2 (real runs 2 and 3): the owner path's screens. Each test below was seen red on main first.

const refusedKey = "Authentication failed with provider claude-max: check its key. Fix it, then Re-run."

// b3 / c13: the failure notice on the card, on its board tile and in the Inbox does not say "Fix it" and stop: each links to the page that fixes it, here the provider's Change the key.
func TestAFailureNoticeLinksToThePageThatFixesIt(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	key, item := waitCard(t, ctx, pool, "dead key", "blocked", refusedKey, "failure", "")
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET blocked_tag='INFRA'`); err != nil {
		t.Fatal(err)
	}
	const href = `href="/integrations/providers/claude-max/key"`
	if pg := get(t, c, base+"/card/"+key); !strings.Contains(pg, `id="blocked-fix" `+href) || !strings.Contains(pg, ">Change the key<") {
		t.Errorf("the card does not link to Change the key:\n%s", pg)
	}
	if tl := tile(get(t, c, base+"/board/demo"), key); !strings.Contains(tl, href) {
		t.Errorf("the tile does not link to Change the key:\n%s", tl)
	}
	if pg := get(t, c, base+fmt.Sprintf("/inbox/%d", item)); !strings.Contains(pg, `id="notice-fix" `+href) || !strings.Contains(pg, ">Change the key<") {
		t.Errorf("the Inbox item does not link to Change the key:\n%s", pg)
	}
}

// b6 / c4: a card in Qualified has a real Start on the board (the same move as Start on the card page); a card that is working has none.
func TestTheBoardCardHasAStart(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	idle, _ := waitCard(t, ctx, pool, "not started", "idle", "", "", "")
	run, _ := waitCard(t, ctx, pool, "working", "running", "writing", "", "")
	board := get(t, c, base+"/board/demo")
	tl := tile(board, idle)
	if !regexp.MustCompile(`action="/cards/` + idle + `/move"[^>]*>.*name="to" value="[a-z0-9_-]+".*<button[^>]*class="[^"]*start[^"]*"[^>]*>Start</button>`).MatchString(tl) {
		t.Errorf("a Qualified tile has no Start:\n%s", tl)
	}
	if tl := tile(board, run); strings.Contains(tl, ">Start<") {
		t.Errorf("a card that is running offers Start:\n%s", tl)
	}
}

// b6 / c4: the add dialog says what Qualified means (nothing runs until Start) and asks for the criterion up front, because Start is refused without one.
func TestTheAddDialogSaysWhatQualifiedMeansAndAsksForTheCriterion(t *testing.T) {
	_, _, c, base := waitsWorld(t)
	d := get(t, c, base+"/cards/new?project=demo")
	if !regexp.MustCompile(`<textarea[^>]*id="f-criteria"[^>]*required`).MatchString(d) {
		t.Errorf("the criterion is not asked for up front:\n%s", d)
	}
	for _, want := range []string{"Start on the card", "Qualified means"} {
		if !strings.Contains(d, want) {
			t.Errorf("the dialog does not say %q:\n%s", want, d)
		}
	}
}

// c8: an owner gate is answered with the same Approve on the card page whichever gate it is: the reviewer's Approve proposal gate, once it waits on the owner, has it too, and it carries the Inbox item.
func TestAnOwnerGateHasApproveOnTheCardPage(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	key, _ := waitCard(t, ctx, pool, "needs the owner", "waiting_gate", "waits for the owner", "", "")
	var raw []byte
	var vid int64
	if err := pool.QueryRow(ctx, `SELECT v.id, v.graph FROM ao.workflow_versions v JOIN ao.workflows w ON w.current_version_id=v.id WHERE w.slug='software'`).Scan(&vid, &raw); err != nil {
		t.Fatal(err)
	}
	g, err := graph.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	node := ""
	for _, n := range g.Nodes {
		if n.Type == graph.Gate && n.Cfg.Gate == "agent" {
			node = n.ID
		}
	}
	if node == "" {
		t.Fatal("the software workflow has no agent gate")
	}
	// the card is at the agent's gate first (a card that moves closes the approvals that are not for its gate); then the reviewer's escalation asks the owner there
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET engine_node=$1, workflow_version_id=$3 WHERE id=(SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$2)`, node, key, vid); err != nil {
		t.Fatal(err)
	}
	var item int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,gate_node_id,from_actor,title,body) SELECT 'gate:'||c.id,'approval',c.id,$2,(SELECT id FROM ao.actors WHERE name='boss'),'Approve the proposal','' FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1 RETURNING id`, key, node).Scan(&item); err != nil {
		t.Fatal(err)
	}
	pg := get(t, c, base+"/card/"+key)
	if !strings.Contains(pg, `id="gate-approve"`) || !strings.Contains(pg, fmt.Sprintf(`name="item" value="%d"`, item)) {
		t.Errorf("the gate that waits on the owner has no Approve on the card:\n%s", pg)
	}
}

// c15: one way to say a time: UTC, labeled.
func TestTheCardClockIsUTCAndLabeled(t *testing.T) {
	w := &W{}
	if got := w.clock(time.Date(2026, 11, 22, 12, 18, 0, 0, time.FixedZone("CET", 3600))); got != "Nov 22, 11:18 UTC" {
		t.Errorf("clock: %q", got)
	}
}

func postForm(t *testing.T, c *http.Client, base, path string, v url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", base+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", base)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// The add card criterion is asked for by the server too, not only by the form's required: a card for the working stages has at least one; "Keep for later" needs none.
func TestAddCardRefusesNoCriterionExceptForLater(t *testing.T) {
	_, pool, c, base := func() (context.Context, *pgxpool.Pool, *http.Client, string) { return waitsWorld(t) }()
	count := func() (n int) { pool.QueryRow(context.Background(), `SELECT count(*) FROM ao.cards`).Scan(&n); return }
	n0 := count()
	for _, crit := range []string{"", " \r\n  "} {
		if code, body := postForm(t, c, base, "/cards", url.Values{"title": {"No criterion"}, "project": {"demo"}, "criteria": {crit}}); code != 422 || !strings.Contains(body, "criterion") {
			t.Errorf("a card with no criterion (%q): %d, want 422 saying so", crit, code)
		}
	}
	if count() != n0 {
		t.Error("a refused card was created")
	}
	if code, _ := postForm(t, c, base, "/cards", url.Values{"title": {"For later"}, "project": {"demo"}, "list": {"later"}}); code != 303 {
		t.Errorf("Keep for later without a criterion: %d, want 303", code)
	}
	if code, _ := postForm(t, c, base, "/cards", url.Values{"title": {"With one"}, "project": {"demo"}, "criteria": {"it works"}}); code != 303 {
		t.Errorf("a card with a criterion: %d, want 303", code)
	}
}

// The card header and the gate box name the same party: a gate the reviewer sent to the owner says "owner" in both, not "reviewer".
func TestGateBoxNamesTheOwnerWhenTheGateWaitsOnTheOwner(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	key, _ := waitCard(t, ctx, pool, "needs the owner", "waiting_gate", "Waiting for you: Approve proposal", "", "")
	var raw []byte
	var vid int64
	pool.QueryRow(ctx, `SELECT v.id, v.graph FROM ao.workflow_versions v JOIN ao.workflows w ON w.current_version_id=v.id WHERE w.slug='software'`).Scan(&vid, &raw)
	g, _ := graph.Parse(raw)
	node := ""
	for _, n := range g.Nodes {
		if n.Type == graph.Gate && n.Cfg.Gate == "agent" {
			node = n.ID
		}
	}
	pool.Exec(ctx, `UPDATE ao.cards SET engine_node=$1, workflow_version_id=$3 WHERE id=(SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$2)`, node, key, vid)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,gate_node_id,from_actor,title,body) SELECT 'gate:'||c.id,'approval',c.id,$2,(SELECT id FROM ao.actors WHERE name='boss'),'Approve the proposal','' FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1`, key, node); err != nil {
		t.Fatal(err)
	}
	pg := get(t, c, base+"/card/"+key)
	if !strings.Contains(pg, "owner, waiting") || strings.Contains(pg, "reviewer, waiting") {
		t.Errorf("the gate box does not name the owner, whom the header says it waits for:\n%s", pg)
	}
}

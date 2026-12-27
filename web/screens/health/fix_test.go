package health

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/egress"
	"agent_orchestrator/pkg/proof"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/pkg/visitor"
	"agent_orchestrator/web/core"
)

func seededDB(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	return ctx, pool
}

// cleaner stands in for the broker: it knows the run's one secret value and takes it out, or does not answer.
type cleaner struct {
	secret string
	fail   bool
	calls  int
}

func (c *cleaner) Redact(_ context.Context, _ string, b []byte) ([]byte, error) {
	c.calls++
	if c.fail {
		return nil, errors.New("the broker does not answer")
	}
	return bytes.ReplaceAll(b, []byte(c.secret), []byte("[redacted]")), nil
}

// canaries are the CI's patterns of secret values (ci/canary-patterns.txt, read, never edited).
func canaries(t *testing.T) []*regexp.Regexp {
	b, err := os.ReadFile("../../../ci/canary-patterns.txt")
	if err != nil {
		t.Fatal(err)
	}
	var rs []*regexp.Regexp
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			rs = append(rs, regexp.MustCompile(l))
		}
	}
	return rs
}

// A run's secret value that reached the product's records (in the recorded diff, as a file name and as a line; in the path of a refused request; in the broker's refusal text)
// never reaches a page: it goes through the broker's redaction with the run's key, and when the broker does not answer nothing of the text is shown, with a line saying why.
func TestARunsSecretInTheRecordsNeverReachesAPage(t *testing.T) {
	ctx, pool := seededDB(t)
	secret := plantedSecret(t)
	pats := canaries(t)
	matched := false
	for _, p := range pats {
		matched = matched || p.MatchString(secret)
	}
	if !matched {
		t.Fatalf("the planted value matches no pattern of ci/canary-patterns.txt")
	}
	run, card, err := dbtest.InsertRun(ctx, pool, "sec-1", "ro", "", 941)
	if err != nil {
		t.Fatal(err)
	}
	var evID int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) VALUES ($1,$2,'branch_diff','Changed files', $3, (SELECT id FROM ao.actors WHERE name='system')) RETURNING id`,
		card, run, "diff --git a/"+secret+".txt b/"+secret+".txt\n+token="+secret+"\n").Scan(&evID); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `INSERT INTO ao.egress_refusals(run_id, at, method, target, result) VALUES ($1, now(), 'GET', $2, 'TCP_DENIED/403')`, run, "evil.test/leak/"+secret)
	pool.Exec(ctx, `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, refusal) VALUES ($1,'site','x','write',false,'refused',$2)`, run, "argument "+secret+" refused")
	var key string
	pool.QueryRow(ctx, `SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, card).Scan(&key)

	cl := &cleaner{secret: secret}
	h := Register(core.Env{Core: core.New(pool, 1), DB: pool, Redact: cl, Squid: "ao-squid"})
	pages := func() map[string]string {
		rs, err := h.runSection(ctx, nil, strconv.FormatInt(run, 10))
		if err != nil {
			t.Fatal(err)
		}
		cs, err := h.cardSection(ctx, nil, key)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		q := httptest.NewRequest("GET", "/evidence/"+strconv.FormatInt(evID, 10)+"/diff", nil)
		q.SetPathValue("id", strconv.FormatInt(evID, 10))
		h.diff(rec, q, nil)
		return map[string]string{"run page": string(rs), "card page": string(cs), "full diff": rec.Body.String()}
	}
	check := func(state string, want map[string]string) {
		for name, s := range pages() {
			for _, p := range pats {
				if p.MatchString(s) {
					t.Errorf("%s, %s shows a value of the pattern %s:\n%s", state, name, p, s)
				}
			}
			if !strings.Contains(s, want[name]) {
				t.Errorf("%s, %s lacks %q:\n%s", state, name, want[name], s)
			}
		}
	}
	check("broker answers", map[string]string{"run page": "evil.test/leak/[redacted]", "card page": "file list not recorded", "full diff": "+token=[redacted]"})
	cl.fail = true
	check("broker down", map[string]string{"run page": "withheld", "card page": "file list not recorded", "full diff": "withheld"})
}

// A proxy line no run's window holds is counted, listed on the status page and warned on by the egress tile, never dropped; a recreated proxy's lost log is shown as a gap.
func TestUnattributedLinesAndGapsAreShown(t *testing.T) {
	ctx, pool := seededDB(t)
	now := time.Now().Add(-time.Minute).Truncate(time.Second)
	if day := time.Now().UTC().Truncate(24 * time.Hour); now.Before(day) {
		now = day // the tile counts today's lines only: a minute ago is yesterday just after midnight
	}
	if _, err := egress.Ingest(ctx, pool, "ao-squid", "10.90", now.UTC().Format(time.RFC3339Nano)+" "+strconv.FormatInt(now.Unix(), 10)+" 10.90.200.4 CONNECT stray.test:443 TCP_TUNNEL/200 10 20"); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `INSERT INTO ao.egress_gaps(squid, gap_from, gap_to) VALUES ('ao-squid', now()-interval '2 hours', now()-interval '1 hour')`)
	h := Register(core.Env{Core: core.New(pool, 1), DB: pool, Squid: "ao-squid"})
	p := h.read(ctx, nil)
	for _, tl := range p.Tiles {
		if tl.Key == "egress" && (tl.Dot == "" || !strings.Contains(tl.Sub, "1 unattributed")) {
			t.Errorf("egress tile with an unattributed line: %+v", tl)
		}
		if tl.Key == "egress" && (!strings.Contains(tl.Sub, "1 unattributed (requests the proxy saw from no agent run") || !strings.Contains(tl.Sub, "nothing to do unless") || strings.Contains(tl.Sub, "network held the address")) {
			t.Errorf("the tile does not say in plain words what unattributed is and whether to act: %q", tl.Sub)
		}
	}
	html, err := h.render("health_page", p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="egress-unattributed"`, "stray.test", "proxy log gap from"} {
		if !strings.Contains(string(html), want) {
			t.Errorf("status page lacks %q", want)
		}
	}
}

// A fresh instance whose proxy has said nothing yet has a reading (the log was read, empty), and the tile and the run page say the same; an instance with no proxy configured says so.
func TestAQuietProxyIsAReadingAndNoProxyIsNotConfigured(t *testing.T) {
	ctx, pool := seededDB(t)
	if _, err := egress.Ingest(ctx, pool, "ao-squid", "10.90", ""); err != nil {
		t.Fatal(err)
	}
	h := &H{Env: core.Env{DB: pool, Squid: "ao-squid"}}
	if tl := h.egressTile(ctx, "now", h.proxyLog(ctx), 0); tl.Dot == "b" || tl.Dot == "n" {
		t.Errorf("a read, empty log: egress tile %+v", tl)
	}
	if pl := h.proxyLog(ctx); pl.Dot != "" {
		t.Errorf("a read, empty log: run page says %q", pl.Text)
	}
	h.Squid = ""
	if tl := h.egressTile(ctx, "now", h.proxyLog(ctx), 0); tl.Dot != "n" || !strings.Contains(tl.Sub, "not configured") {
		t.Errorf("no proxy configured: egress tile %+v", tl)
	}
}

// The tile shows what the reader took and skipped, warns when the last pass skipped lines and took none (a format drift), and when runs have been live for minutes with no request.
func TestTheEgressTileShowsWhatWasReadAndWarnsOnSilence(t *testing.T) {
	ctx, pool := seededDB(t)
	now := time.Now().Add(-time.Minute).Truncate(time.Second)
	stamp := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339Nano) + " " }
	ts := strconv.FormatInt(now.Unix(), 10)
	egress.Ingest(ctx, pool, "ao-squid", "10.90", stamp(0)+ts+" 10.90.200.4 CONNECT a.test:443 TCP_TUNNEL/200 1 2\n"+stamp(time.Millisecond)+"squid says hello")
	h := &H{Env: core.Env{DB: pool, Squid: "ao-squid"}}
	if tl := h.egressTile(ctx, "now", h.proxyLog(ctx), 0); !strings.Contains(tl.Sub, "1 line") || !strings.Contains(tl.Sub, "1 skipped") {
		t.Errorf("tile does not show lines and skipped: %+v", tl)
	}
	egress.Ingest(ctx, pool, "ao-squid", "10.90", stamp(2*time.Millisecond)+ts+" 10.90.200.4 CONNECT a.test:443 TCP_TUNNEL/200 1 2 3 4")
	if tl := h.egressTile(ctx, "now", h.proxyLog(ctx), 0); tl.Dot == "" || !strings.Contains(tl.Sub, "skipped") {
		t.Errorf("a pass that skipped and took nothing: tile %+v", tl)
	}
	egress.Ingest(ctx, pool, "ao-squid", "10.90", "") // a quiet pass reads nothing: the drift is not over
	if tl := h.egressTile(ctx, "now", h.proxyLog(ctx), 0); tl.Dot == "" || !strings.Contains(tl.Sub, "has the log format changed") {
		t.Errorf("a quiet pass after a drift cleared the warning: tile %+v", tl)
	}
	egress.Ingest(ctx, pool, "ao-squid", "10.90", stamp(3*time.Millisecond)+ts+" 10.90.200.4 CONNECT a.test:443 TCP_TUNNEL/200 1 2")
	if tl := h.egressTile(ctx, "now", h.proxyLog(ctx), 0); strings.Contains(tl.Sub, "has the log format changed") {
		t.Errorf("a line taken did not end the drift: tile %+v", tl)
	}
	pool.Exec(ctx, `DELETE FROM ao.egress_hosts`)
	egress.Ingest(ctx, pool, "ao-squid", "10.90", "")
	run, _, _ := dbtest.InsertRun(ctx, pool, "live-1", "ro", "", 951)
	pool.Exec(ctx, `UPDATE ao.runs SET status='running', created_at=now()-interval '20 minutes' WHERE id=$1`, run)
	if tl := h.egressTile(ctx, "now", h.proxyLog(ctx), 0); tl.Dot == "" || !strings.Contains(tl.Sub, "live") {
		t.Errorf("a run live for 20 minutes and no request: tile %+v", tl)
	}
}

// An ended run whose network's end was never recorded says so on its page.
func TestAnEndedRunWithAnOpenWindowSaysEndNotRecorded(t *testing.T) {
	ctx, pool := seededDB(t)
	run, _, _ := dbtest.InsertRun(ctx, pool, "open-1", "ro", "", 961)
	pool.Exec(ctx, `UPDATE ao.runs SET status='ok' WHERE id=$1`, run)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.run_networks(run_id, octet, network, net_from) VALUES ($1, 9, 'aonet-open-1', now()-interval '1 hour')`, run); err != nil {
		t.Fatal(err)
	}
	h := Register(core.Env{Core: core.New(pool, 1), DB: pool, Squid: "ao-squid"})
	rs, err := h.runSection(ctx, nil, strconv.FormatInt(run, 10))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rs), "end not recorded") {
		t.Errorf("run page:\n%s", rs)
	}
}

// The card page: a record by any actor of kind system is the product's; the diff's file list is the one kept (clean) when the record was written: a view neither writes it nor asks
// the broker; the rule is applied once per ended run, not per view.
func TestTheCardPageIsCheap(t *testing.T) {
	ctx, pool := seededDB(t)
	run, card, _ := dbtest.InsertRun(ctx, pool, "card-1", "ro", "", 971)
	pool.Exec(ctx, `UPDATE ao.runs SET status='ok', result='{"verdict":"pass"}' WHERE id=$1`, run)
	pool.Exec(ctx, `INSERT INTO ao.actors(kind, name) VALUES ('system', 'importer')`)
	var evID int64
	pool.QueryRow(ctx, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) VALUES ($1,$2,'branch_diff','Changed files', 'diff --git a/a.go b/a.go', (SELECT id FROM ao.actors WHERE name='importer')) RETURNING id`, card, run).Scan(&evID)
	var key string
	pool.QueryRow(ctx, `SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, card).Scan(&key)
	cl := &cleaner{}
	h := Register(core.Env{Core: core.New(pool, 1), DB: pool, Redact: cl, Squid: "ao-squid"})
	calls := 0
	h.check = func(ctx context.Context, q visitor.Q, id int64, d proof.Declared, touched []string) (proof.Rule, error) {
		calls++
		return proof.Check(ctx, q, id, d, touched)
	}
	view := func() string {
		cs, err := h.cardSection(ctx, nil, key)
		if err != nil {
			t.Fatal(err)
		}
		return string(cs)
	}
	var kept int
	if s := view(); !strings.Contains(s, "file list not recorded") || pool.QueryRow(ctx, `SELECT count(*) FROM ao.evidence_files`).Scan(&kept) != nil || kept != 0 {
		t.Errorf("a record with no kept list: a view wrote %d lists, or showed:\n%s", kept, s)
	}
	pool.Exec(ctx, `INSERT INTO ao.evidence_files(evidence_id, n, files) VALUES ($1, 1, '{a.go}')`, evID) // as cmd/ao recordFiles keeps it
	for i := 0; i < 2; i++ {
		cs, err := h.cardSection(ctx, nil, key)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(cs), `data-by="product"`) || !strings.Contains(string(cs), "1 file: a.go") {
			t.Errorf("a record by a system actor not named system:\n%s", cs)
		}
	}
	if calls != 1 {
		t.Errorf("the rule was applied %d times for three views of an ended run", calls)
	}
	if cl.calls != 0 {
		t.Errorf("the card page asked the broker %d times: the kept list is clean already", cl.calls)
	}
}

// A run whose network window overlaps a recorded gap in the proxy's log says the gap on its page, not "no request"; a gap outside its window is not its own.
func TestALogGapInTheRunsWindowIsShownOnItsPage(t *testing.T) {
	ctx, pool := seededDB(t)
	run, _, _ := dbtest.InsertRun(ctx, pool, "gap-1", "ro", "", 981)
	pool.Exec(ctx, `UPDATE ao.runs SET status='ok' WHERE id=$1`, run)
	pool.Exec(ctx, `INSERT INTO ao.run_networks(run_id, octet, network, net_from, net_to) VALUES ($1, 9, 'aonet-gap-1', now()-interval '3 hours', now()-interval '2 hours')`, run)
	pool.Exec(ctx, `INSERT INTO ao.egress_gaps(squid, gap_from, gap_to) VALUES ('ao-squid', now()-interval '5 hours', now()-interval '4 hours')`)
	h := Register(core.Env{Core: core.New(pool, 1), DB: pool, Squid: "ao-squid"})
	page := func() string {
		rs, err := h.runSection(ctx, nil, strconv.FormatInt(run, 10))
		if err != nil {
			t.Fatal(err)
		}
		return string(rs)
	}
	if s := page(); strings.Contains(s, "proxy log gap") || !strings.Contains(s, "No request of this run") {
		t.Errorf("a gap before the run's window is shown as its own:\n%s", s)
	}
	pool.Exec(ctx, `INSERT INTO ao.egress_gaps(squid, gap_from, gap_to) VALUES ('ao-squid', now()-interval '150 minutes', now()-interval '140 minutes')`)
	if s := page(); strings.Contains(s, "No request of this run") || !strings.Contains(s, "requests in that time are not known") {
		t.Errorf("a gap in the run's window:\n%s", s)
	}
}

// plantedSecret is a value of a secret's shape, kept in testdata/secret.canary (ci/gates/canary.sh leaves .canary files out on purpose).
func plantedSecret(t *testing.T) string {
	b, err := os.ReadFile("testdata/secret.canary")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// Every command Paranoia ran stays on the card: the older ones are folded, never dropped, and the count is all of them.
func TestTheCardHidesNoCommandParanoiaRan(t *testing.T) {
	ctx, pool := seededDB(t)
	run, card, _ := dbtest.InsertRun(ctx, pool, "card-1", "ro", "", 972)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.run_checks(run_id,card_id,command,state,exit_code,closed_at) SELECT $1,$2,'check-'||n,'done',0,now() FROM generate_series(1,15) n`, run, card); err != nil {
		t.Fatal(err)
	}
	var key string
	pool.QueryRow(ctx, `SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, card).Scan(&key)
	h := Register(core.Env{Core: core.New(pool, 1), DB: pool, Redact: &cleaner{}, Squid: "ao-squid"})
	cs, err := h.cardSection(ctx, nil, key)
	if err != nil {
		t.Fatal(err)
	}
	s := string(cs)
	for n := 1; n <= 15; n++ {
		if !strings.Contains(s, fmt.Sprintf(">check-%d<", n)) {
			t.Errorf("check-%d is not on the card", n)
		}
	}
	for _, want := range []string{`num">15</span>`, "Older commands (3)"} {
		if !strings.Contains(s, want) {
			t.Errorf("the card section lacks %q", want)
		}
	}
}

package health

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/egress"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
)

// The sections and the status page read from a real database: a run whose network was recorded, its proxy lines taken in by pkg/egress, a broker refusal, and the product's own
// record of the card's change next to an agent's attachment.
func TestTheSectionsAndTheStatusPageReadTheRecords(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, card, err := dbtest.InsertRun(ctx, pool, "health-1", "ro", "", 931)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	if day := time.Now().UTC().Truncate(24 * time.Hour); t0.Before(day) {
		t0 = day // the tile counts today (UTC): the lines must not fall on yesterday
	}
	pool.Exec(ctx, `UPDATE ao.runs SET status='running', result='{"verdict":"pass"}' WHERE id=$1`, run)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.run_networks(run_id, octet, network, net_from) VALUES ($1, 9, 'aonet-health-1', $2)`, run, t0); err != nil {
		t.Fatal(err)
	}
	line := func(sec int, s string) string {
		return t0.Add(time.Duration(sec)*time.Second+time.Millisecond).UTC().Format(time.RFC3339Nano) + " " + strconv.FormatInt(t0.Unix()+int64(sec), 10) + " " + s
	}
	if _, err := egress.Ingest(ctx, pool, "ao-squid", "10.90", strings.Join([]string{
		line(5, "10.90.9.4 CONNECT openrouter.ai:443 TCP_TUNNEL/200 1200 50000"),
		line(6, "10.90.9.4 CONNECT denied.example.invalid:443 TCP_DENIED/403 0 0"),
	}, "\n")); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, refusal) VALUES ($1,'site','delete_post','write',false,'refused','tool not in this run''s set')`, run)
	// real run 4: the client of every run asks each server `server/discover` at its start and the gateway does not serve it; that is protocol negotiation, not an agent's action, so it is not a refusal
	for _, srv := range []string{"agent_memory", "project_memory", "factory"} {
		pool.Exec(ctx, `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, refusal) VALUES ($1,$2,'server/discover','-',false,'refused','method is not served')`, run, srv)
	}
	pool.Exec(ctx, `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, refusal) VALUES ($1,'site','resources/read','-',false,'refused','method is not served')`, run) // an unserved method that is no probe: a refusal like any
	pool.Exec(ctx, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) VALUES ($1,$2,'branch_diff','Changed files (recorded by the product)', 'diff --git a/a.go b/a.go', (SELECT id FROM ao.actors WHERE name='system')),
		($1,$2,'report','what I saw','looks fine',(SELECT id FROM ao.actors WHERE name='engineer'))`, card, run)
	pool.Exec(ctx, `INSERT INTO ao.evidence_files(evidence_id, n, files) SELECT id, 1, '{a.go}' FROM ao.evidence WHERE run_id=$1 AND kind='branch_diff'`, run) // as cmd/ao recordFiles keeps it

	srv := core.New(pool, 1)
	boom := errors.New("connection refused")
	h := Register(core.Env{Core: srv, DB: pool, RunDir: t.TempDir(), Squid: "ao-squid", Probes: ready.Probes{
		DiskUsedPercent: func(string) (int, error) { return 42, nil },
		SquidUp:         func(context.Context) error { return nil },
		BrokerUp:        func(context.Context) error { return boom },
		VaultUnsealed:   func(context.Context) error { return nil }}})

	rs, err := h.runSection(ctx, nil, strconv.FormatInt(run, 10))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`data-host="openrouter.ai"`, "48.8 KB", `<tr class="health-refused" data-host="denied.example.invalid">`, `data-wall="egress proxy"`, `data-wall="broker"`, "site · delete_post", "aonet-health-1 (octet 9)"} {
		if !strings.Contains(string(rs), want) {
			t.Errorf("run section lacks %q:\n%s", want, rs)
		}
	}
	if strings.Contains(string(rs), " · server/discover") {
		t.Errorf("the run's refusals list the product's own discover probes:\n%s", rs)
	}
	if !strings.Contains(string(rs), `Refusals <span class="small text-body-secondary num">3</span>`) {
		t.Errorf("the run's refusal count is not the three real ones (one proxy, two broker):\n%s", rs)
	}
	var key string
	pool.QueryRow(ctx, `SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, card).Scan(&key)
	cs, err := h.cardSection(ctx, nil, key)
	if err != nil {
		t.Fatal(err)
	}
	s := string(cs)
	for _, want := range []string{"1 file: a.go", `data-by="product"`, `data-by="agent"`, "attached by engineer", "/evidence/", "2 hosts · 2 requests", "blocked at the network wall: 1 · tool calls refused: 2", "web requests the run's network refused", "applied now to R-"} {
		if !strings.Contains(s, want) {
			t.Errorf("card section lacks %q:\n%s", want, s)
		}
	}
	if strings.Index(s, `data-by="product"`) > strings.Index(s, `data-by="agent"`) {
		t.Error("the product's record is not listed under its own heading first")
	}
	p := h.read(ctx, nil)
	byKey := map[string]Tile{}
	for _, tl := range p.Tiles {
		byKey[tl.Key] = tl
		if tl.Source == "" || tl.At == "" {
			t.Errorf("tile %s states no source or time", tl.Key)
		}
	}
	if tl := byKey["services"]; tl.Dot != "b" || !strings.Contains(tl.Sub, "broker") {
		t.Errorf("a broker that does not answer: services tile %+v", tl)
	}
	if tl := byKey["egress"]; tl.Dot != "" || tl.Val != "1 refused" || !strings.Contains(tl.Sub, "2 requests") {
		t.Errorf("egress tile %+v", tl)
	}
	if tl := byKey["disk"]; tl.Val != "42%" || tl.Dot != "" {
		t.Errorf("disk tile %+v", tl)
	}
	if tl := byKey["runs"]; tl.Val != "1 live" {
		t.Errorf("runs tile %+v", tl)
	}
	for _, s := range p.Services {
		if s.Name == "memory service" && s.Dot != "n" {
			t.Errorf("a memory service the instance does not have shows %+v", s)
		}
	}
	// the page is behind the sign-in, and the full diff is served only for the product's own kind
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(ts.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther && resp.StatusCode != http.StatusFound {
		t.Errorf("/health without a session answered %d", resp.StatusCode)
	}
}

// A log never read is a failed reading, never a quiet day.
func TestAnUnreadProxyLogIsNoReading(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	h := &H{Env: core.Env{DB: pool, Squid: "ao-squid"}}
	if tl := h.egressTile(ctx, "now", h.proxyLog(ctx), 0); tl.Dot != "b" || tl.Val != "no reading" {
		t.Fatalf("egress tile with no read log = %+v", tl)
	}
	pool.Exec(ctx, `INSERT INTO ao.egress_cursor(squid, stamp_ns, read_at) VALUES ('ao-squid', 1, now()-interval '10 minutes')`)
	if tl := h.egressTile(ctx, "now", h.proxyLog(ctx), 0); tl.Dot != "b" || !strings.Contains(tl.Sub, "last read") {
		t.Fatalf("egress tile with a stale read = %+v", tl)
	}
}

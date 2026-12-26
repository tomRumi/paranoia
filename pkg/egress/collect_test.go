package egress_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/egress"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

func db(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	return ctx, pool
}

// two runs on octet 7, one after the other: the first held 10.90.7.0/24 from t0 to t0+100 s, the second from t0+200 s on.
func twoRunsOnOneOctet(t *testing.T, ctx context.Context, pool *pgxpool.Pool, t0 time.Time) (int64, int64) {
	a, _, err := dbtest.InsertRun(ctx, pool, "egress-a", "ro", "", 801)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := dbtest.InsertRun(ctx, pool, "egress-b", "ro", "", 802)
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET status='ok' WHERE id=$1`, a)
	pool.Exec(ctx, `UPDATE ao.runs SET status='running' WHERE id=$1`, b)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.run_networks(run_id, octet, network, net_from, net_to) VALUES ($1,7,'aonet-egress-a',$3,$4), ($2,7,'aonet-egress-b',$5,NULL)`,
		a, b, t0, t0.Add(100*time.Second), t0.Add(200*time.Second)); err != nil {
		t.Fatal(err)
	}
	return a, b
}

func logged(t0 time.Time, sec int, line string) string {
	return fmt.Sprintf("%s %d %s", t0.Add(time.Duration(sec)*time.Second+time.Millisecond).UTC().Format(time.RFC3339Nano), t0.Unix()+int64(sec), line)
}

// The collector's whole promise: each line counted once, for the run whose network held the address at that time; both formats; refusals kept with their time; squid's own
// messages and cut lines skipped and counted; a second pass over the same text (a restart, an overlapping --since) changes nothing.
func TestIngestAttributesCountsOnceAndKeepsRefusals(t *testing.T) {
	ctx, pool := db(t)
	t0 := time.Now().Add(-time.Hour).Truncate(time.Second)
	a, b := twoRunsOnOneOctet(t, ctx, pool, t0)
	text := strings.Join([]string{
		logged(t0, 10, "10.90.7.5 CONNECT openrouter.ai:443 TCP_TUNNEL/200"),             // run a, CI format: sizes unknown
		logged(t0, 20, "10.90.7.5 CONNECT denied.example.invalid:443 TCP_DENIED/403"),    // run a, refused
		logged(t0, 210, "10.90.7.5 CONNECT openrouter.ai:443 TCP_TUNNEL/200 1500 40000"), // run b, same address
		logged(t0, 220, "10.90.7.5 CONNECT openrouter.ai:443 TCP_TUNNEL/200 500 2000"),
		logged(t0, 230, "10.90.7.5 GET http://evil.test/x?token=abc TCP_DENIED/403 300 0"),
		logged(t0, 240, "10.90.9.5 CONNECT nobody.test:443 TCP_DENIED/403"), // no run held octet 9
		logged(t0, 241, "2026/11/11 23:26:20| Accepting HTTP Socket connections"),
		logged(t0, 242, "10.90.7.5 CONNECT cut"),
	}, "\n")
	for pass := 0; pass < 2; pass++ {
		took, err := egress.Ingest(ctx, pool, "sq", "10.90", text)
		if err != nil {
			t.Fatal(err)
		}
		if pass == 0 && (took.Lines != 6 || took.Skipped != 2) || pass == 1 && (took.Lines != 0 || took.Old != 8) {
			t.Fatalf("pass %d took %+v", pass, took)
		}
	}
	type row struct {
		req, ref int
		out, in  *int64
	}
	get := func(run int64, host string) row {
		var r row
		if err := pool.QueryRow(ctx, `SELECT sum(requests), sum(refused), sum(bytes_out), sum(bytes_in) FROM ao.egress_hosts WHERE run_id=$1 AND host=$2`, run, host).Scan(&r.req, &r.ref, &r.out, &r.in); err != nil {
			t.Fatalf("run %d host %s: %v", run, host, err)
		}
		return r
	}
	if r := get(a, "openrouter.ai"); r.req != 1 || r.out != nil {
		t.Errorf("run a openrouter.ai = %+v, want 1 request with unknown sizes", r)
	}
	if r := get(a, "denied.example.invalid"); r.req != 1 || r.ref != 1 {
		t.Errorf("run a denied = %+v", r)
	}
	if r := get(b, "openrouter.ai"); r.req != 2 || r.out == nil || *r.out != 2000 || *r.in != 42000 {
		t.Errorf("run b openrouter.ai = %+v, want 2 requests, 2000 out, 42000 in", r)
	}
	if r := get(0, "nobody.test"); r.req != 1 || r.ref != 1 {
		t.Errorf("unattributed = %+v", r)
	}
	var targets []string
	rows, _ := pool.Query(ctx, `SELECT run_id, target, result FROM ao.egress_refusals ORDER BY id`)
	for rows.Next() {
		var run int64
		var tg, res string
		rows.Scan(&run, &tg, &res)
		targets = append(targets, fmt.Sprintf("%d %s %s", run, tg, res))
	}
	rows.Close()
	want := []string{fmt.Sprintf("%d denied.example.invalid:443 TCP_DENIED/403", a), fmt.Sprintf("%d evil.test/x TCP_DENIED/403", b), "0 nobody.test:443 TCP_DENIED/403"}
	if strings.Join(targets, "|") != strings.Join(want, "|") {
		t.Errorf("refusals = %q, want %q (the query never kept)", targets, want)
	}
	var lines, skipped int
	pool.QueryRow(ctx, `SELECT lines, skipped FROM ao.egress_cursor WHERE squid='sq'`).Scan(&lines, &skipped)
	if lines != 6 || skipped != 2 {
		t.Errorf("cursor counts lines %d skipped %d, want 6 and 2", lines, skipped)
	}
}

// The refused requests of one run are capped; their count is not.
func TestRefusalsAreCappedPerRun(t *testing.T) {
	ctx, pool := db(t)
	t0 := time.Now().Add(-time.Hour).Truncate(time.Second)
	a, _ := twoRunsOnOneOctet(t, ctx, pool, t0)
	var b strings.Builder
	for i := 0; i < egress.RefusalCap+5; i++ {
		fmt.Fprintf(&b, "%s %d 10.90.7.5 CONNECT x%d.test:443 TCP_DENIED/403\n", t0.Add(time.Duration(i)*time.Millisecond+time.Second).UTC().Format(time.RFC3339Nano), t0.Unix()+1, i)
	}
	if _, err := egress.Ingest(ctx, pool, "sq", "10.90", b.String()); err != nil {
		t.Fatal(err)
	}
	var kept, counted int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.egress_refusals WHERE run_id=$1`, a).Scan(&kept)
	pool.QueryRow(ctx, `SELECT sum(refused) FROM ao.egress_hosts WHERE run_id=$1`, a).Scan(&counted)
	if kept != egress.RefusalCap || counted != egress.RefusalCap+5 {
		t.Fatalf("kept %d counted %d", kept, counted)
	}
}

// Once asks podman for the log since the cursor (podman's own --since and --timestamps), and a second pass does not take the same line again.
func TestOnceAsksSinceTheCursor(t *testing.T) {
	ctx, pool := db(t)
	stamp := time.Now().Add(-time.Minute).UTC()
	f := &fakeProxy{id: "c1", started: stamp.Add(-time.Hour).Format(time.RFC3339Nano), logs: stamp.Format(time.RFC3339Nano) + " 1794439152 10.90.1.98 CONNECT a.test:443 TCP_DENIED/403"}
	c := &egress.Collector{DB: pool, Squid: "sq", Base: "10.90", Pod: f.pod}
	for i := 0; i < 2; i++ {
		if err := c.Once(ctx); err != nil {
			t.Fatal(err)
		}
	}
	calls := f.logCalls()
	if last := calls[len(calls)-1]; arg(last, "--since") != stamp.Format(time.RFC3339Nano) || last[len(last)-1] != "sq" || arg(last, "--timestamps") == "" {
		t.Fatalf("podman was asked %q", last)
	}
	var n int
	pool.QueryRow(ctx, `SELECT lines FROM ao.egress_cursor WHERE squid='sq'`).Scan(&n)
	if n != 1 {
		t.Fatalf("the same line was taken %d times", n)
	}
}

// One line the database will not take (a NUL in its host) is counted skipped and said so; the lines around it are taken in and the cursor moves on: it never stalls on one row.
func TestOneBadLineDoesNotStallTheCursor(t *testing.T) {
	ctx, pool := db(t)
	t0 := time.Now().Add(-time.Hour).Truncate(time.Second)
	a, _ := twoRunsOnOneOctet(t, ctx, pool, t0)
	text := strings.Join([]string{
		logged(t0, 10, "10.90.7.5 CONNECT good.test:443 TCP_TUNNEL/200"),
		logged(t0, 11, "10.90.7.5 CONNECT bad\x00host.test:443 TCP_TUNNEL/200"),
		logged(t0, 12, "10.90.7.5 CONNECT good.test:443 TCP_TUNNEL/200"),
	}, "\n")
	if _, err := egress.Ingest(ctx, pool, "sq", "10.90", text); err != nil {
		t.Fatalf("one bad row stopped the pass: %v", err)
	}
	var n, lines, skipped int
	var why *string
	pool.QueryRow(ctx, `SELECT coalesce(sum(requests),0) FROM ao.egress_hosts WHERE run_id=$1 AND host='good.test'`, a).Scan(&n)
	pool.QueryRow(ctx, `SELECT lines, skipped, last_skip FROM ao.egress_cursor WHERE squid='sq'`).Scan(&lines, &skipped, &why)
	if n != 2 || lines != 2 || skipped != 1 || why == nil || *why == "" {
		t.Fatalf("good lines %d, cursor lines %d skipped %d why %v", n, lines, skipped, why)
	}
}

// Unattributed refused requests are capped per day, not for all time: a day's flood never hides the next day's.
func TestUnattributedRefusalsAreCappedPerDay(t *testing.T) {
	ctx, pool := db(t)
	old := time.Now().Add(-72 * time.Hour).Truncate(time.Second)
	today := time.Now().Add(-time.Minute).Truncate(time.Second)
	var b strings.Builder
	for i := 0; i < egress.RefusalCap+5; i++ {
		fmt.Fprintf(&b, "%s %d 10.90.250.5 CONNECT x%d.test:443 TCP_DENIED/403\n", old.Add(time.Duration(i)*time.Millisecond).UTC().Format(time.RFC3339Nano), old.Unix(), i)
	}
	for i := 0; i < 3; i++ {
		fmt.Fprintf(&b, "%s %d 10.90.250.5 CONNECT y%d.test:443 TCP_DENIED/403\n", today.Add(time.Duration(i)*time.Millisecond).UTC().Format(time.RFC3339Nano), today.Unix(), i)
	}
	if _, err := egress.Ingest(ctx, pool, "sq", "10.90", b.String()); err != nil {
		t.Fatal(err)
	}
	var kept int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.egress_refusals WHERE run_id=0 AND at >= $1`, today).Scan(&kept)
	if kept != 3 {
		t.Fatalf("today's unattributed refusals kept: %d, want 3", kept)
	}
}

// fakeProxy answers the collector's podman calls: inspect names the container (id and start), logs answers nothing; every call is kept.
type fakeProxy struct {
	id, started, logs string
	asked             [][]string
}

func (f *fakeProxy) pod(_ context.Context, args ...string) (string, error) {
	f.asked = append(f.asked, args)
	if args[0] == "inspect" || args[0] == "container" {
		return f.id + " " + f.started, nil
	}
	return f.logs, nil
}

func (f *fakeProxy) logCalls() [][]string {
	var out [][]string
	for _, a := range f.asked {
		if a[0] == "logs" {
			out = append(out, a)
		}
	}
	return out
}

func arg(args []string, name string) string {
	for i := range args[:len(args)-1] {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

// The first pass reads its 48 hours in bounded pieces (each call has its own --since and --until, so no call has to read the whole of it within one timeout), and they cover it.
func TestTheFirstPassReadsInBoundedChunks(t *testing.T) {
	ctx, pool := db(t)
	f := &fakeProxy{id: "c1", started: time.Now().Add(-100 * time.Hour).UTC().Format(time.RFC3339Nano)}
	c := &egress.Collector{DB: pool, Squid: "sq", Base: "10.90", Pod: f.pod}
	if err := c.Once(ctx); err != nil {
		t.Fatal(err)
	}
	calls := f.logCalls()
	if len(calls) < 2 {
		t.Fatalf("the first pass made %d podman logs calls: %q", len(calls), calls)
	}
	var prev time.Time
	for i, a := range calls {
		s, err1 := time.Parse(time.RFC3339Nano, arg(a, "--since"))
		u, err2 := time.Parse(time.RFC3339Nano, arg(a, "--until"))
		if err1 != nil || err2 != nil || u.Sub(s) > egress.Chunk || !u.After(s) || (i > 0 && !s.Equal(prev)) {
			t.Fatalf("call %d %q: not a bounded piece following the last", i, a)
		}
		prev = u
	}
	if time.Since(prev) > time.Minute {
		t.Fatalf("the pieces stop at %v, not now", prev)
	}
}

// A recreated proxy container (another id) lost the log between the last line taken and its start: a gap row says so. A restart of the same container is no gap.
func TestARecreatedProxyLeavesAGap(t *testing.T) {
	ctx, pool := db(t)
	f := &fakeProxy{id: "c1", started: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)}
	c := &egress.Collector{DB: pool, Squid: "sq", Base: "10.90", Pod: f.pod}
	gaps := func() int {
		var n int
		pool.QueryRow(ctx, `SELECT count(*) FROM ao.egress_gaps WHERE squid='sq'`).Scan(&n)
		return n
	}
	c.Once(ctx)
	f.started = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano) // restarted, same container
	c.Once(ctx)
	if gaps() != 0 {
		t.Fatal("a restart of the same container recorded a gap")
	}
	f.id, f.started = "c2", time.Now().UTC().Format(time.RFC3339Nano)
	c.Once(ctx)
	if gaps() != 1 {
		t.Fatalf("a recreated container: %d gaps", gaps())
	}
	var from, to time.Time
	pool.QueryRow(ctx, `SELECT gap_from, gap_to FROM ao.egress_gaps WHERE squid='sq'`).Scan(&from, &to)
	if time.Since(from) > egress.FirstLook+time.Hour || !from.Before(to) {
		t.Fatalf("the gap runs from %v to %v", from, to)
	}
	var id string
	pool.QueryRow(ctx, `SELECT container FROM ao.egress_cursor WHERE squid='sq'`).Scan(&id)
	if id != "c2" {
		t.Fatalf("the cursor names container %q after the gap", id)
	}
}

// A run whose session was deleted keeps its counts, and no refused address is written for it again.
func TestNoRefusalIsKeptForADeletedRun(t *testing.T) {
	ctx, pool := db(t)
	t0 := time.Now().Add(-time.Hour).Truncate(time.Second)
	a, _ := twoRunsOnOneOctet(t, ctx, pool, t0)
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET log_deleted_at=now() WHERE id=$1`, a); err != nil {
		t.Fatal(err)
	}
	if _, err := egress.Ingest(ctx, pool, "sq", "10.90", logged(t0, 20, "10.90.7.5 CONNECT private.example:443 TCP_DENIED/403")); err != nil {
		t.Fatal(err)
	}
	var kept, counted int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.egress_refusals`).Scan(&kept)
	pool.QueryRow(ctx, `SELECT sum(refused) FROM ao.egress_hosts WHERE run_id=$1`, a).Scan(&counted)
	if kept != 0 || counted != 1 {
		t.Errorf("kept %d counted %d, want 0 and 1", kept, counted)
	}
}

// Package gate holds the Engine gate's tests that run in one process (EG1 corruption proofs, EG2 move table, EG3 random walks): a real Postgres, the real engine
// (driven one tick at a time so a seed replays), the fake launcher and the fake connector. World is their common floor. Nothing here is imported by the product.
package gate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/ci/engine/invariants"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// Project is the slug of the software project every gate test uses: the REAL six-stage software graph of seed/graphs/software.json, bound to a project with
// every slot filled and the fake connector.
const Project = "sw"

// Roles of the real graph's moves table plus the login roles the web layer turns into move roles.
var GraphRoles = []string{"owner", "deputy-owner", "architect", "engineer", "reviewer", "tester"}

// World is one database, one engine, one fake world around it.
type World struct {
	T       testing.TB
	Ctx     context.Context
	Pool    *pgxpool.Pool
	DSN     string
	FL      *fakes.Launcher
	CN      *fakes.Connector
	Conn    engine.Connector // what the engine calls: CN, or the real guard around the seed's fake connector (Options.Guard)
	Br      engine.Branches  // nil = CN; a test with a real code host sets it, then Restart
	Eng     engine.Engine
	Cfg     engine.Config
	Owner   int64 // actor id of a user with the owner role
	Member  int64 // actor id of a user with the member role
	GS      *invariants.Graphs
	Clock   time.Duration // simulated time that has been added by Advance
	tmark   time.Time     // when HoldTime last looked at the timers
	snapIDs []int64       // the timers it saw then (cards waiting for simulated time) and their due times
	snapDue []time.Time
	seq     int

	closeOnce sync.Once
	mu        sync.Mutex
	failAt    map[int64]*failure
	Ticks     int
	// CheckEvery makes every Settle end with all invariants (the tests that drive cards by hand switch it on).
	CheckEvery bool
	// OnClaimed runs after a claim committed and before its transition starts (the lease is then in the row).
	OnClaimed func(card int64)
}

type failure struct {
	Point string // begin | after_start | before_commit
	N     int
}

// Options change the floor.
type Options struct {
	WipLimit  int // default 2
	MaxAgents int // default 3
	Rounds    int // review_rounds, default 2
	// Graph: the file of a workflow (relative to this package) the project runs instead of the real software graph. For tests of rules the real graph cannot show (a hand move
	// to Done from an early stage, a back edge to a node inside a stage). The project has no connector then.
	Graph string
	// Guard: when set, the engine's connector is the seed's fake connector run through pkg/connector's Runner (the real guard) with this as its connector_config, not the unguarded
	// engine fake (w.CN, which then sees no calls).
	Guard map[string]any
}

// NewWorld builds the floor. The engine is NOT started: tests call Drain.
func NewWorld(t testing.TB, o Options) *World {
	t.Helper()
	if o.WipLimit == 0 {
		o.WipLimit = 2
	}
	if o.MaxAgents == 0 {
		o.MaxAgents = 3
	}
	if o.Rounds == 0 {
		o.Rounds = 2
	}
	dsn := dbtest.New(t)
	ctx := context.Background()
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hd := t.TempDir()
	os.WriteFile(filepath.Join(hd, "run"), []byte("#!/bin/sh\n"), 0o755)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../fixtures/projects", HarnessDir: hd, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	w := &World{T: t, Ctx: ctx, Pool: pool, DSN: dsn, FL: fakes.New(), CN: fakes.NewConnector(), GS: &invariants.Graphs{}, failAt: map[int64]*failure{}}
	w.Conn = w.CN
	if o.Guard != nil {
		w.Conn = newRealGuard(t, o.Guard)
	}
	w.FL.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Hold }
	for _, u := range []struct {
		dst  *int64
		name string
		role string
	}{{&w.Owner, "gate-owner", "owner"}, {&w.Member, "gate-member", "member"}} {
		if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user',$1) RETURNING id`, u.name).Scan(u.dst); err != nil {
			t.Fatal(err)
		}
		w.X(`INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,$2,$2,$3,'x')`, *u.dst, u.name, u.role)
	}
	w.X(`UPDATE ao.settings SET value='100' WHERE key='max_agents_global'`)
	w.X(`UPDATE ao.settings SET value='100000000' WHERE key='no_progress_minutes'`)
	w.X(`UPDATE ao.settings SET value='100000000' WHERE key='run_horizon_hours'`) // the model has no hung-run move: its simulated time must not end a run by the no-progress rule
	// the software project: the real graph, its own env (a copy of the template, as a new project gets), the server slots the graph names filled, the fake connector
	workflow, connector := "software", "fake"
	if o.Graph != "" {
		workflow, connector = w.addWorkflow(o.Graph), ""
	}
	// made from the templates as provision makes a project: its own copy of the workflow and of the template env in the same transaction (design fn-projenv 2, 11)
	dbtest.Project(t, w.Ctx, w.Pool, workflow, `INSERT INTO ao.projects(slug,prefix,kind,workflow_id,connector,wip_limit,max_agents,review_rounds,goals)
		SELECT $1,'SW','software',(SELECT id FROM ao.workflows WHERE slug=$5),NULLIF($6,''),$2,$3,$4,'engine gate' RETURNING id`,
		Project, o.WipLimit, o.MaxAgents, o.Rounds, workflow, connector)
	dbtest.Slots(t, w.Ctx, w.Pool, Project, `'{"playwright":1}'::jsonb`)
	w.X(`UPDATE ao.projects SET evidence='{"kind":"web","url":"http://site.test"}' WHERE slug=$1`, Project) // a project with a site: the live check runs
	// the slot target is answered by the project's targets (migration 0740): server 1 is the project's one target, which its agents may change
	w.X(`INSERT INTO ao.project_targets(project_id,name,may_change,tool_server_id) SELECT id,'site',true,1 FROM ao.projects WHERE slug=$1`, Project)
	w.Cfg = engine.Config{Workers: 1, TxTimeout: 10 * time.Second, RunPoll: time.Hour, Safety: time.Hour, Instance: "gate",
		Hooks: &engine.Hooks{At: w.hook, Claimed: func(ctx context.Context, card int64) {
			if w.OnClaimed != nil {
				w.OnClaimed(card)
			}
		}}}
	w.Restart()
	t.Cleanup(w.Close)
	return w
}

// addWorkflow saves a workflow file as a template, the way the seed does (validated first), and returns its slug.
func (w *World) addWorkflow(path string) string {
	w.T.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		w.T.Fatal(err)
	}
	g, err := graph.Parse(raw)
	if err != nil {
		w.T.Fatal(err)
	}
	if errs := graph.Validate(g, graph.Catalog{}); len(errs) > 0 {
		w.T.Fatalf("%s breaks the workflow rules: %v", path, errs)
	}
	slug := strings.TrimSuffix(filepath.Base(path), ".json")
	var wid, vid, sys int64
	if err := w.Pool.QueryRow(w.Ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ($1,$1,'template') RETURNING id`, slug).Scan(&wid); err != nil {
		w.T.Fatal(err)
	}
	w.Pool.QueryRow(w.Ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&sys)
	if err := w.Pool.QueryRow(w.Ctx, `INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by) VALUES ($1,1,$2,$3,'test',$4) RETURNING id`, wid, raw, g.SHA256, sys).Scan(&vid); err != nil {
		w.T.Fatal(err)
	}
	w.X(`UPDATE ao.workflows SET current_version_id=$2 WHERE id=$1`, wid, vid)
	return slug
}

// Close drops the world's database now. The CI Postgres is shared with other workers, and a database is about 9 MB: a test that makes
// many worlds must give each back as soon as it is done (the first run of the move table filled the old tmpfs and killed the server).
func (w *World) Close() {
	w.closeOnce.Do(func() {
		w.Pool.Close()
		cfg, err := pgx.ParseConfig(w.DSN)
		if err != nil {
			return
		}
		c, err := pgx.Connect(context.Background(), os.Getenv("AO_TEST_DSN"))
		if err != nil {
			return
		}
		defer c.Close(context.Background())
		c.Exec(context.Background(), `DROP DATABASE IF EXISTS `+pgx.Identifier{cfg.Database}.Sanitize()+` WITH (FORCE)`)
	})
}

// Restart replaces the engine with a new one on the same database and the same containers: what a process restart does. Nothing is carried over in memory.
func (w *World) Restart() {
	w.T.Helper()
	if w.FL.HeadOf == nil {
		cn := w.CN
		w.FL.HeadOf = func(s contract.WakeSpec) string {
			h, _ := cn.Head(context.Background(), s.Project, s.CardKey)
			return h
		}
	}
	br := w.Br
	if br == nil {
		br = w.CN
	}
	e, err := engine.New(w.Pool, engine.Deps{Launcher: w.FL, Connector: w.Conn, Branches: br, Evidence: evidence.Checker{}, Notify: store.Notifier{}}, w.Cfg)
	if err != nil {
		w.T.Fatal(err)
	}
	w.Eng = e
}

func (w *World) hook(ctx context.Context, tx pgx.Tx, point string, c engine.CardRef) {
	w.mu.Lock()
	f := w.failAt[c.ID]
	fire := f != nil && f.N > 0 && f.Point == point
	if fire {
		f.N--
	}
	w.mu.Unlock()
	if fire {
		panic(fmt.Sprintf("injected failure at %s", point))
	}
}

// FailNext makes the next n transitions of the card fail at the point (the transaction rolls back, as if the process had hit an error there).
func (w *World) FailNext(card int64, point string, n int) {
	w.mu.Lock()
	w.failAt[card] = &failure{point, n}
	w.mu.Unlock()
}

// X executes SQL and fails the test on error.
func (w *World) X(sql string, a ...any) {
	w.T.Helper()
	if _, err := w.Pool.Exec(w.Ctx, sql, a...); err != nil {
		w.T.Fatalf("%v\n%s", err, sql)
	}
}

// Int runs a query that returns one integer.
func (w *World) Int(sql string, a ...any) int {
	w.T.Helper()
	var n int
	if err := w.Pool.QueryRow(w.Ctx, sql, a...).Scan(&n); err != nil {
		w.T.Fatalf("%v\n%s", err, sql)
	}
	return n
}

// Str runs a query that returns one string ("" for NULL).
func (w *World) Str(sql string, a ...any) string {
	w.T.Helper()
	var s *string
	if err := w.Pool.QueryRow(w.Ctx, sql, a...).Scan(&s); err != nil && err != pgx.ErrNoRows {
		w.T.Fatalf("%v\n%s", err, sql)
	}
	if s == nil {
		return ""
	}
	return *s
}

// Strs runs a query that returns one string per row.
func (w *World) Strs(sql string, a ...any) []string {
	w.T.Helper()
	rows, err := w.Pool.Query(w.Ctx, sql, a...)
	if err != nil {
		w.T.Fatalf("%v\n%s", err, sql)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			w.T.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// NewCard creates a card in Backlog.
func (w *World) NewCard(title string) int64 {
	w.T.Helper()
	w.seq++
	var id int64
	err := w.Pool.QueryRow(w.Ctx, `WITH n AS (UPDATE ao.projects SET next_card_no=next_card_no+1 WHERE slug=$1 RETURNING id, next_card_no-1 AS no)
		, c AS (INSERT INTO ao.cards(project_id,no,title,stage_key,created_by) SELECT id,no,$2,'backlog',$3 FROM n RETURNING id), k AS (INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) SELECT id,'A1',1,'the work is done',true,'test',now() FROM c) SELECT id FROM c`, Project, title, w.Owner).Scan(&id)
	if err != nil {
		w.T.Fatal(err)
	}
	return id
}

// Who is the sender of a command: a login role and the move role the web layer derives from it.
type Who struct {
	Move    string // the role of the graph's moves table; "" = a viewer: may do nothing
	Decider bool   // the owner role
	Actor   int64
}

// AsOwner passes gates and moves as the owner.
func (w *World) AsOwner() Who { return Who{"owner", true, w.Owner} }

// AsMember is an admin or member login: design 12, permission is true for the owner and false for anyone else, so it moves, cancels, re-runs and decides nothing.
func (w *World) AsMember() Who { return Who{"", false, w.Member} }

// Cmd applies one command as `who`. Every command gets a fresh id unless c.ID is set.
func (w *World) Cmd(who Who, c contract.Command) (contract.Result, error) {
	w.T.Helper()
	if c.ID == "" {
		w.seq++
		c.ID = fmt.Sprintf("g-%d", w.seq)
	}
	c.By, c.Role, c.Decider = contract.ActorID(who.Actor), who.Move, who.Decider
	if c.Round == 0 {
		c.Round = -1
	}
	res, err := engine.Apply(w.Ctx, w.Eng, w.Pool, c)
	engine.Settle(w.Eng)
	return res, err
}

// Move is a move command as the owner.
func (w *World) Move(card int64, to string) error {
	_, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "move", Card: card, ToStage: to})
	return err
}

// Drain ticks the engine until nothing is due. It fails the test on an infrastructure error, and on a runaway.
func (w *World) Drain() {
	w.T.Helper()
	for i := 0; ; i++ {
		if i > 5000 {
			w.T.Fatalf("the engine did not settle in 5000 ticks")
		}
		did, err := engine.Tick(w.Ctx, w.Eng)
		if err != nil {
			w.T.Fatalf("tick: %v", err)
		}
		w.Ticks++
		if !did {
			break
		}
	}
	engine.Settle(w.Eng)
}

// Poll makes the card's running run due now: the 1 s poll of production, which the walk's engine has set to an hour so that no time passes by itself.
func (w *World) Poll(card int64) {
	w.X(`UPDATE ao.cards SET due_at=now() WHERE id=$1 AND state='running'`, card)
}

// HoldTime cancels, for the timers that wait for simulated time, the real time that has passed since the last call. The clock of this world is the simulated one (Advance), and a
// 30 s re-check must not run out because the box was loaded and slow between two steps: without this the random walk failed in about 1 of 7 runs of 10,000 steps on a loaded
// box (a card that waited for the switch was started by the engine, correctly by the real clock, while the model, which counts simulated time only, still had it waiting:
// seed 1007, episode 2). Only a timer that existed at the previous call and has not been touched since (the same due time) is moved, by exactly the real time since that call;
// a timer made in between had no part of that time to lose (a first version moved every timer and pushed new ones too far: the model's "due exactly now" then failed,
// seed 1002, step 604). Short timers (retry pauses, leases) are the world's Settle business and unchanged. Advance forgets the list: the time before the next call is not cancelled.
func (w *World) HoldTime() {
	w.T.Helper()
	const timers = `state IN ('waiting_slot','waiting_wip','waiting_infra','waiting_provider') AND due_at > now()`
	if len(w.snapIDs) > 0 {
		el := time.Since(w.tmark)
		w.X(`UPDATE ao.cards c SET due_at=c.due_at+$3::interval FROM unnest($1::bigint[], $2::timestamptz[]) AS s(id, due) WHERE c.id=s.id AND c.due_at=s.due AND c.`+timers,
			w.snapIDs, w.snapDue, fmt.Sprintf("%d milliseconds", el.Milliseconds()))
	}
	w.snapIDs, w.snapDue = nil, nil
	rows, err := w.Pool.Query(w.Ctx, `SELECT id, due_at FROM ao.cards WHERE `+timers)
	if err != nil {
		w.T.Fatal(err)
	}
	for rows.Next() {
		var id int64
		var due time.Time
		rows.Scan(&id, &due)
		w.snapIDs, w.snapDue = append(w.snapIDs, id), append(w.snapDue, due)
	}
	rows.Close()
	w.tmark = time.Now()
}

// Advance lets simulated time pass: every stored timestamp moves back by d, so the engine finds leases, retry pauses, deadlines and timeouts d older. Order is preserved
// (all columns move together). Running cards are polled, as the 1 s poll would have done in that time.
func (w *World) Advance(d time.Duration) {
	w.T.Helper()
	w.snapIDs, w.snapDue = nil, nil
	s := fmt.Sprintf("%d milliseconds", d.Milliseconds())
	tx, err := w.Pool.Begin(w.Ctx)
	if err != nil {
		w.T.Fatal(err)
	}
	defer tx.Rollback(w.Ctx)
	tx.Exec(w.Ctx, `ALTER TABLE ao.history DISABLE TRIGGER history_append_only`) // the clock moves for history too: it is the test's clock, not an edit of what happened
	for _, q := range []string{
		`UPDATE ao.cards SET created_at=created_at-$1::interval, updated_at=updated_at-$1::interval, due_at=due_at-$1::interval, claimed_until=claimed_until-$1::interval, waiting_since=waiting_since-$1::interval, done_at=done_at-$1::interval`,
		`UPDATE ao.runs SET created_at=created_at-$1::interval, started_at=started_at-$1::interval, ended_at=ended_at-$1::interval`,
		`UPDATE ao.decisions SET created_at=created_at-$1::interval, decided_at=decided_at-$1::interval`,
		`UPDATE ao.history SET at=at-$1::interval`,
		`UPDATE ao.commands SET at=at-$1::interval`,
		`UPDATE ao.effects SET started_at=started_at-$1::interval, ended_at=ended_at-$1::interval`,
		`UPDATE ao.inbox_items SET created_at=created_at-$1::interval, resolved_at=resolved_at-$1::interval`,
	} {
		if _, err := tx.Exec(w.Ctx, q, s); err != nil {
			w.T.Fatalf("%v\n%s", err, q)
		}
	}
	tx.Exec(w.Ctx, `ALTER TABLE ao.history ENABLE TRIGGER history_append_only`)
	tx.Exec(w.Ctx, `UPDATE ao.cards SET due_at=now() WHERE state='running'`)
	if err := tx.Commit(w.Ctx); err != nil {
		w.T.Fatal(err)
	}
	w.Clock += d
}

// Settle drains, and while a short timer is pending (a retry pause, a lease of a failed attempt, up to 15 s away) lets that time pass and drains again.
func (w *World) Settle() {
	w.T.Helper()
	for i := 0; i < 40; i++ {
		w.Drain()
		pending := w.Int(`SELECT count(*) FROM ao.cards WHERE (state='ready' AND due_at > now() AND due_at < now() + interval '15 seconds') OR (claimed_until > now() AND claimed_until < now() + interval '15 seconds')`)
		if pending == 0 {
			if w.CheckEvery {
				w.RequireHealthy("after settle")
			}
			return
		}
		w.Advance(15 * time.Second)
	}
	w.T.Fatalf("short timers did not run out in 40 rounds")
}

// Check runs every invariant and returns what is broken.
func (w *World) Check() []invariants.Violation {
	w.T.Helper()
	vs, err := invariants.Check(w.Ctx, w.Pool, w.GS)
	if err != nil {
		w.T.Fatalf("invariants: %v", err)
	}
	return vs
}

// RequireHealthy fails the test on any violated invariant.
func (w *World) RequireHealthy(when string) {
	w.T.Helper()
	if vs := w.Check(); len(vs) > 0 {
		for _, v := range vs {
			w.T.Errorf("%s: %s", when, v)
		}
		w.T.FailNow()
	}
}

// View is a card as the tests read it.
type View struct {
	ID                                   int64
	Key, State, Detail, Node, Stage, Tag string
	BlockedFrom                          string
	Placement, Attempts                  int
	Wip                                  bool
	Rounds                               string
}

func (w *World) View(card int64) View {
	w.T.Helper()
	v := View{ID: card}
	if err := w.Pool.QueryRow(w.Ctx, `SELECT p.prefix||'-'||c.no, c.state, c.state_detail, coalesce(c.engine_node,''), c.stage_key, coalesce(c.blocked_tag,''), coalesce(c.blocked_from_stage,''), c.placement_seq, c.attempts, c.wip_held, c.rounds::text
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, card).Scan(&v.Key, &v.State, &v.Detail, &v.Node, &v.Stage, &v.Tag, &v.BlockedFrom, &v.Placement, &v.Attempts, &v.Wip, &v.Rounds); err != nil {
		w.T.Fatal(err)
	}
	return v
}

// RunOf returns the container name of the card's live run, or "".
func (w *World) RunOf(card int64) string {
	return w.Str(`SELECT container_name FROM ao.runs WHERE card_id=$1 AND status IN ('starting','running') ORDER BY id DESC LIMIT 1`, card)
}

// Finish ends the card's live container with this exit and lets the engine see it (the poll comes). Returns false when there is none.
func (w *World) Finish(card int64, x fakes.Exit) bool {
	n := w.RunOf(card)
	if n == "" || !w.FL.Finish(n, x) {
		return false
	}
	w.Poll(card)
	return true
}

// PassResult is a result.json with this verdict.
func PassResult(verdict string) string {
	return fmt.Sprintf(`{"verdict":%q,"summary":"fake"}`, verdict)
}

// Evidence items a gate of the real graph asks for. The names are the model's.
const (
	EvToolCall   = "toolcall" // a recorded, allowed, ok read on a server that is not project memory: the reviewer's own read
	EvReport     = "report"
	EvScreenshot = "screenshot"
	EvDiff       = "diff"
	EvArtifact   = "artifact" // an artifact the reviewer produced (the 'ran the checks itself' evidence of the build gate)
	EvStep       = "step"     // an own look of the run (a command that ended ok, or a read under /work that ended ok: evidence.OwnLook): the reviewer's look at a project that has no tool server
)

// GiveEvidence writes the rows of one evidence item for the card, as the broker and the importer do: every row belongs to the run that produced it, which here is the card's
// latest run (the live one, or the one that has just ended). With no run at all nothing could have been produced, and nothing is written. (The first version of these tests
// wrote rows with no run, which is what let a check that looks at the whole card pass: nothing in them said whose evidence it was.)
func (w *World) GiveEvidence(card int64, item string) {
	w.T.Helper()
	w.seq++
	run := w.Int(`SELECT coalesce((SELECT id FROM ao.runs WHERE card_id=$1 ORDER BY id DESC LIMIT 1),0)`, card)
	if run == 0 {
		return
	}
	switch item {
	case EvReport:
		w.X(`INSERT INTO ao.evidence(card_id,run_id,kind,title,created_by) VALUES ($1,$2,$3,$3,$4)`, card, run, item, w.Owner)
	case EvDiff:
		// the run's own file of kind diff, and what a real run also has: the product's record of the card's branch against main (cmd/ao recordChange, once per run, by the system actor). The diff
		// gate reads that record for the change itself (evidence.branchState), so a run that changed a file has one that holds a diff.
		w.X(`INSERT INTO ao.evidence(card_id,run_id,kind,title,created_by) VALUES ($1,$2,$3,$3,$4)`, card, run, item, w.Owner)
		w.X(`INSERT INTO ao.evidence(card_id,run_id,kind,title,body,created_by) SELECT $1,$2,'branch_diff','Changed files: the card branch against main (recorded by the product)','diff --git a/fake.txt b/fake.txt',(SELECT id FROM ao.actors WHERE name='system')
			WHERE NOT EXISTS (SELECT 1 FROM ao.evidence WHERE run_id=$2 AND kind='branch_diff')`, card, run)
	case EvScreenshot: // a screenshot is a stored image: the importer stores a file only if its bytes are of the kind's type (evidence.Typed), and the gate reads that
		var aid int64
		if err := w.Pool.QueryRow(w.Ctx, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES ($1,'shot.png','image/png',4) RETURNING id`, fmt.Sprintf("%064d", w.seq)).Scan(&aid); err != nil {
			w.T.Fatal(err)
		}
		w.X(`INSERT INTO ao.evidence(card_id,run_id,kind,title,artifact_id,created_by) VALUES ($1,$2,'screenshot','screenshot',$3,$4)`, card, run, aid, w.Owner)
	case EvToolCall:
		w.X(`INSERT INTO ao.tool_calls(run_id,server,tool,class,allowed,status) VALUES ($1,'target','read_page','read',true,'ok')`, run)
	case EvStep:
		// what a real reviewer's run records: a command that ended ok (the harness writes the call, then its result)
		w.X(`INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,$2,'tool','Bash {"command":"git diff origin/main"}'), ($1,$3,'tool','result ok')`, run, w.seq*2, w.seq*2+1)
	case EvArtifact:
		var aid int64
		if err := w.Pool.QueryRow(w.Ctx, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES ($1,'check.txt','text/plain',4) RETURNING id`, fmt.Sprintf("%064d", w.seq)).Scan(&aid); err != nil {
			w.T.Fatal(err)
		}
		w.X(`INSERT INTO ao.evidence(card_id,run_id,kind,title,artifact_id,created_by) VALUES ($1,$2,'reviewer_check','checks',$3,$4)`, card, run, aid, w.Owner)
	}
}

// Ask does what the broker's ask_owner does during the card's live run: one Inbox question for that run, nothing else. The run then ends its turn (exit 0, no result) and the
// engine parks the card. Returns the Inbox item.
func (w *World) Ask(card int64, question string, options string) int64 {
	w.T.Helper()
	w.seq++
	var id int64
	if err := w.Pool.QueryRow(w.Ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body, options)
		SELECT 'ask:'||r.run_key||':'||$4::int, 'question', r.card_id, r.id, r.agent_id, $2, $2, $3::jsonb FROM ao.runs r WHERE r.card_id=$1 AND r.status IN ('starting','running') RETURNING id`,
		card, question, options, w.seq).Scan(&id); err != nil {
		w.T.Fatalf("ask: %v (the card has no live run?)", err)
	}
	return id
}

func engineSweep(w *World) { engine.Sweep(w.Ctx, w.Eng) }

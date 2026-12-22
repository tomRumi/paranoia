// Command engd is the test driver of the adversarial engine suite (ci/engine). It wires the real engine, the real podman
// launcher and the fake harness to a small HTTP API on loopback, and injects the faults the suite asks for through the
// engine's Hooks. It is test code: nothing in the product imports it.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
)

type fault struct {
	Point string `json:"point"` // begin, after_start, after_remove, before_commit
	Match string `json:"match"` // substring of the card title
	Do    string `json:"do"`    // exit, panic_dirty, hang, kill_backend, sleep, rendezvous, crash
	Once  bool   `json:"once"`  // only the first time for this card (kept in a file, so it survives the crash it causes)
	Times int    `json:"times"` // only the first N times for this card (counted in files, so they survive a crash)
	Node  string `json:"node"`  // only when the card is at this node
	Ms    int    `json:"ms"`    // for sleep
}

// counting wraps the podman launcher: every successful `podman run` is a line in the start log, and titles pick the fake harness script.
type counting struct {
	engine.Launcher
	log string
}

func (c counting) Start(ctx context.Context, s contract.WakeSpec) error {
	if err := c.Launcher.Start(ctx, s); err != nil {
		return err
	}
	f, err := os.OpenFile(c.log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		fmt.Fprintln(f, s.Name)
		f.Close()
	}
	return nil
}

func (c counting) Prepare(ctx context.Context, s contract.WakeSpec) (contract.WakeSpec, error) {
	if strings.Contains(s.CardTitle, "badimg") {
		s.Image = "localhost/does-not-exist:1"
	}
	return c.Launcher.Prepare(ctx, s)
}

// script turns a title like "t1 s=12 x=15 v=bug hang" into the fake harness script.
func script(s contract.WakeSpec) []byte {
	m := map[string]any{"sleep": 1, "events": 2}
	for _, w := range strings.Fields(s.CardTitle) {
		switch {
		case strings.HasPrefix(w, "s="):
			m["sleep"], _ = strconv.Atoi(w[2:])
		case strings.HasPrefix(w, "x="):
			m["exit"], _ = strconv.Atoi(w[2:])
		case strings.HasPrefix(w, "v="):
			m["verdict"] = w[2:]
		case strings.HasPrefix(w, "fv="): // result.json claims this verdict whatever the agent submitted
			m["file_verdict"] = w[3:]
		case w == "hang":
			m["hang"] = true
		case w == "noresult":
			m["result"] = false
		case w == "nosubmit": // never calls submit_result
			m["submit"] = false
		case strings.HasPrefix(w, "rp="): // the harness's ready verb reports a problem: env, cfg or prov (the provider is the cause)
			m["ready_problem"] = w[3:]
		case strings.HasPrefix(w, "tool="): // call a factory tool through the broker's socket
			m["tool"] = w[5:]
		case strings.HasPrefix(w, "fault="):
			m["fault"] = w[6:]
		case strings.HasPrefix(w, "write="):
			m["write"] = w[6:]
		}
	}
	b, _ := json.Marshal(m)
	return b
}

func envInt(k string, d int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return d
}

func envDur(k string, d time.Duration) time.Duration {
	if v, err := time.ParseDuration(os.Getenv(k)); err == nil {
		return v
	}
	return d
}

func main() {
	if len(os.Args) < 2 {
		fmt.Println("usage: engd setup|serve")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	var pool *pgxpool.Pool
	for i := 0; ; i++ { // Postgres down at start: wait for it, do not crash (test 2)
		p, err := store.Open(ctx, os.Getenv("AO_DSN"))
		if err == nil {
			pool = p
			break
		}
		if ctx.Err() != nil || i > 120 {
			fmt.Fprintln(os.Stderr, "engd: database not reachable:", err)
			os.Exit(1)
		}
		time.Sleep(time.Second)
	}
	defer pool.Close()
	switch os.Args[1] {
	case "setup":
		setup(ctx, pool)
	case "serve":
		serve(ctx, pool)
	case "chaossetup":
		chaosSetup(ctx, pool)
	case "chaos":
		chaosServe(ctx, pool)
	}
}

func setup(ctx context.Context, pool *pgxpool.Pool) {
	root := os.Getenv("SEED")
	if root == "" {
		root = "seed"
	}
	out, err := seed.Apply(ctx, pool, root, seed.Options{HarnessDir: os.Getenv("HARNESS_DIR"), ContractOK: true, ProjectsDir: fixtureProjects()})
	if err != nil {
		fmt.Fprintln(os.Stderr, "setup: seed:", err)
		os.Exit(1)
	}
	fmt.Println("seed:", out)
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			fmt.Fprintln(os.Stderr, "setup:", err)
			os.Exit(1)
		}
	}
	x(`INSERT INTO ao.actors(kind,name) VALUES ('user','adv-owner') ON CONFLICT DO NOTHING`)
	if ref := os.Getenv("ENV_IMAGE"); ref != "" { // the walled runs need an image with curl (the broker's socket is reached with it): the CI env image instead of the alpine placeholder
		bare, dig, err := contract.SplitImage(ref, os.Getenv("ENV_DIGEST"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "setup:", err)
			os.Exit(1)
		}
		x(`UPDATE ao.env_versions SET image_ref=$1, image_digest=$2`, bare, dig)
	}
	x(`UPDATE ao.settings SET value='40' WHERE key='max_agents_global'`)
	x(`UPDATE ao.settings SET value='100000000' WHERE key='no_progress_minutes'`)
	x(`UPDATE ao.settings SET value='100000000' WHERE key='run_horizon_hours'`) // the suites hold containers on purpose; no hung-run rule in them
	files, _ := filepath.Glob(filepath.Join(os.Getenv("GRAPHS"), "*.json"))
	for _, f := range files {
		raw, _ := os.ReadFile(f) // stored as given: the bad graph must reach the engine, Validate is not run here on purpose
		slug := strings.TrimSuffix(filepath.Base(f), ".json")
		x(`INSERT INTO ao.workflows(slug,name,kind) VALUES ($1,$1,'template') ON CONFLICT DO NOTHING`, slug)
		x(`INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,created_by)
			SELECT w.id,1,$2::jsonb,md5($3::text),(SELECT id FROM ao.actors WHERE name='system') FROM ao.workflows w WHERE w.slug=$1 AND NOT EXISTS (SELECT 1 FROM ao.workflow_versions v WHERE v.workflow_id=w.id)`, slug, raw, string(raw))
		x(`UPDATE ao.workflows w SET current_version_id=(SELECT id FROM ao.workflow_versions v WHERE v.workflow_id=w.id ORDER BY version DESC LIMIT 1) WHERE w.slug=$1 AND current_version_id IS NULL`, slug)
		pre := strings.ToUpper(strings.ReplaceAll(slug, "-", ""))
		var pid int64
		tx, err := pool.Begin(ctx) // the project, its env and its own workflow (a copy of the template) in one transaction, as provision makes them (design fn-projenv 2, 11)
		if err == nil && tx.QueryRow(ctx, `INSERT INTO ao.projects(slug,prefix,kind,workflow_id,wip_limit,max_agents,review_rounds,goals)
			SELECT $1,$2,'software',w.id,50,50,3,'adversarial suite' FROM ao.workflows w WHERE w.slug=$1 ON CONFLICT DO NOTHING RETURNING id`, slug, pre).Scan(&pid) == nil {
			var sys, tpl int64
			tpl, err = store.TemplateEnv(ctx, tx)
			if err == nil {
				err = tx.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&sys)
			}
			if err == nil {
				_, err = store.GiveProjectEnv(ctx, tx, pid, tpl, sys)
			}
			if err == nil {
				_, err = store.GiveProjectWorkflow(ctx, tx, pid, slug, sys)
			}
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "setup: the project, its env and its workflow:", err)
			os.Exit(1)
		}
	}
	fmt.Println("setup: ok")
}

func serve(ctx context.Context, pool *pgxpool.Pool) {
	runDir := os.Getenv("RUNDIR")
	os.MkdirAll(runDir, 0o777)
	var faults []fault
	if f := os.Getenv("FAULTS"); f != "" {
		if err := json.Unmarshal([]byte(f), &faults); err != nil {
			fmt.Fprintln(os.Stderr, "FAULTS:", err)
			os.Exit(2)
		}
	}
	var mu sync.Mutex
	marked := func(c engine.CardRef, i int) bool { // true when this fault already fired for this card
		p := filepath.Join(runDir, fmt.Sprintf(".fault-%d-%s", i, c.UID))
		mu.Lock()
		defer mu.Unlock()
		if _, err := os.Stat(p); err == nil {
			return true
		}
		os.WriteFile(p, nil, 0o644)
		return false
	}
	counted := func(c engine.CardRef, i, max int) bool { // true while the fault has fired fewer than max times for this card
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for n < max {
			if _, err := os.Stat(filepath.Join(runDir, fmt.Sprintf(".fault-%d-%s-%d", i, c.UID, n))); err != nil {
				break
			}
			n++
		}
		if n >= max {
			return false
		}
		os.WriteFile(filepath.Join(runDir, fmt.Sprintf(".fault-%d-%s-%d", i, c.UID, n)), nil, 0o644)
		return true
	}
	hooks := &engine.Hooks{At: func(ctx context.Context, tx pgx.Tx, point string, c engine.CardRef) {
		for i, f := range faults {
			if f.Point != point || !strings.Contains(c.Title, f.Match) || (f.Node != "" && f.Node != c.Node) {
				continue
			}
			if f.Once && marked(c, i) {
				continue
			}
			if f.Times > 0 && !counted(c, i, f.Times) {
				continue
			}
			switch f.Do {
			case "exit":
				fmt.Fprintf(os.Stderr, "engd: fault exit at %s for %s\n", point, c.Title)
				os.Exit(3)
			case "sleep":
				time.Sleep(time.Duration(f.Ms) * time.Millisecond)
			case "rendezvous": // wait (at most Ms) until a second card has reached this same fault: a race that does not depend on how fast a loaded box wakes its workers
				os.WriteFile(filepath.Join(runDir, fmt.Sprintf(".rv-%d-%s", i, c.UID)), nil, 0o644)
				for end := time.Now().Add(time.Duration(f.Ms) * time.Millisecond); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
					if m, _ := filepath.Glob(filepath.Join(runDir, fmt.Sprintf(".rv-%d-*", i))); len(m) >= 2 {
						break
					}
				}
			case "panic_dirty":
				tx.Exec(ctx, `INSERT INTO ao.effects(key,kind,policy,status,card_id) VALUES ('dirty/'||$1,'dirty','retry_safe','started',$2)`, c.UID, c.ID)
				var m map[string]int
				m["x"] = 1
			case "hang":
				<-ctx.Done()
			case "kill_backend":
				if tx != nil {
					tx.Exec(ctx, `SELECT pg_terminate_backend(pg_backend_pid())`)
				}
			}
		}
	}}
	base, readiness := newLauncher(pool, runDir)
	l := counting{Launcher: base, log: filepath.Join(runDir, "starts.log")}
	eng, err := engine.New(pool, engine.Deps{Launcher: l, Evidence: evidence.Checker{}, Notify: store.Notifier{}, Ready: readiness}, engine.Config{ReadyRetry: envDur("READY_RETRY", 0),
		Workers: envInt("WORKERS", 4), TimeoutUnit: envDur("TIMEOUT_UNIT", time.Second),
		TxTimeout: envDur("TX_TIMEOUT", 15*time.Second), JanitorEvery: envDur("JANITOR_EVERY", 30*time.Second), Safety: time.Second, RunPoll: time.Second, Instance: os.Getenv("INSTANCE"), Hooks: hooks})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='adv-owner'`).Scan(&owner)
	fmt.Printf("%s engd up pid=%d workers=%d\n", time.Now().Format("15:04:05.000"), os.Getpid(), envInt("WORKERS", 4))
	mux := http.NewServeMux()
	say := func(w http.ResponseWriter, code int, s string) { w.WriteHeader(code); fmt.Fprintln(w, s) }
	cmd := func(kind string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			card, _ := strconv.ParseInt(q.Get("card"), 10, 64)
			id := q.Get("cmd")
			if id == "" {
				id = fmt.Sprintf("%s:%d:%d", kind, card, time.Now().UnixNano())
			}
			c := contract.Command{ID: id, Kind: kind, Card: card, Node: q.Get("node"), Round: -1, By: contract.ActorID(owner), Role: "owner", Decider: true, Reason: q.Get("reason"), ToStage: q.Get("to")}
			if p, err := strconv.Atoi(q.Get("placement")); err == nil {
				c.Placement = p
			}
			res, err := engine.Apply(r.Context(), eng, pool, c)
			if rf, ok := err.(contract.Refusal); ok {
				say(w, rf.Code, rf.Text)
			} else if err != nil {
				say(w, 500, err.Error())
			} else if res.Duplicate {
				say(w, 200, "duplicate command ignored")
			} else {
				say(w, 200, res.Message)
			}
		}
	}
	for _, k := range []string{"approve", "send_back", "move", "cancel", "rerun"} {
		mux.HandleFunc("/"+k, cmd(k))
	}
	mux.HandleFunc("/card", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var id int64
		err := pool.QueryRow(r.Context(), `WITH n AS (UPDATE ao.projects SET next_card_no=next_card_no+1 WHERE slug=$1 RETURNING id, next_card_no-1 AS no)
			, c AS (INSERT INTO ao.cards(project_id,no,title,stage_key,created_by) SELECT id,no,$2,'backlog',$3 FROM n RETURNING id), k AS (INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) SELECT id,'A1',1,'the work is done',true,'test',now() FROM c) SELECT id FROM c`, q.Get("project"), q.Get("title"), owner).Scan(&id)
		if err != nil {
			say(w, 500, err.Error())
			return
		}
		fmt.Fprintln(w, id)
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		var j []byte
		err := pool.QueryRow(r.Context(), `SELECT row_to_json(x) FROM (SELECT id,uid,title,state,state_detail,engine_node,attempts,placement_seq,due_at,rounds,blocked_tag FROM ao.cards WHERE id=$1) x`, r.URL.Query().Get("card")).Scan(&j)
		if err != nil {
			say(w, 404, err.Error())
			return
		}
		w.Write(j)
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(eng.Health(r.Context()))
	})
	srv := &http.Server{Addr: "127.0.0.1:" + os.Getenv("PORT"), Handler: mux}
	go srv.ListenAndServe()
	eng.Run(ctx)
	fmt.Printf("%s engd: shutting down (containers keep running)\n", time.Now().Format("15:04:05.000"))
	srv.Shutdown(context.Background())
}

// fixtureProjects is the directory of fixture projects (check, demo, second) the CI database is seeded with besides the product seed; FIXTURE_PROJECTS overrides it.
func fixtureProjects() string {
	if d := os.Getenv("FIXTURE_PROJECTS"); d != "" {
		return d
	}
	return "ci/fixtures/projects"
}

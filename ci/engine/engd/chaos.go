package main

// engd chaos: the system under test of the chaos soak (ci/engine/chaos.sh). The real engine, the real podman launcher, the fake harness, the fake connector, and the
// REAL web handlers (board, card page, Inbox, SSE, /healthz) on a loopback port, so that the load generator clicks through HTTP as the owner does. Fault knobs are
// files in <RUNDIR>/ctl/ that the supervisor writes and this process reads at every use, so a knob needs no restart. Test code: nothing in the product imports it.

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/migrations"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/launcher"
	lfakes "agent_orchestrator/pkg/launcher/fakes"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/work"
)

func ctlRead(run, name string) string {
	b, err := os.ReadFile(filepath.Join(run, "ctl", name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func ctlInt(run, name string) int {
	n, _ := strconv.Atoi(ctlRead(run, name))
	return n
}

// chaosSetup seeds the database with the generic seed and the software project of the soak: the REAL six-stage graph, every slot filled, the fake connector.
func chaosSetup(ctx context.Context, pool *pgxpool.Pool) {
	root := os.Getenv("SEED")
	if root == "" {
		root = "seed"
	}
	if _, err := seed.Apply(ctx, pool, root, seed.Options{HarnessDir: os.Getenv("HARNESS_DIR"), ContractOK: true, ProjectsDir: fixtureProjects()}); err != nil {
		fmt.Fprintln(os.Stderr, "setup: seed:", err)
		os.Exit(1)
	}
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			fmt.Fprintln(os.Stderr, "setup:", err, sql)
			os.Exit(1)
		}
	}
	x(`UPDATE ao.settings SET value='12' WHERE key='max_agents_global'`)
	x(`UPDATE ao.settings SET value='100000000' WHERE key='no_progress_minutes'`)
	x(`UPDATE ao.settings SET value='100000000' WHERE key='run_horizon_hours'`)
	x(`UPDATE ao.settings SET value='1' WHERE key='backoff_minutes'`)
	// the project, its env (a copy of the template env) and its own workflow (a copy of the template software) in one transaction, as provision makes them (migration 0705 checks at commit)
	var pid int64
	tx, err := pool.Begin(ctx)
	if err == nil && tx.QueryRow(ctx, `INSERT INTO ao.projects(slug,prefix,kind,workflow_id,connector,wip_limit,max_agents,review_rounds,goals)
		SELECT 'sw','SW','software',(SELECT id FROM ao.workflows WHERE slug='software'),'fake',8,10,3,'chaos soak'
		ON CONFLICT (slug) DO NOTHING RETURNING id`).Scan(&pid) == nil {
		var tpl, sys int64
		tpl, err = store.TemplateEnv(ctx, tx)
		if err == nil {
			err = tx.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&sys)
		}
		if err == nil {
			_, err = store.GiveProjectEnv(ctx, tx, pid, tpl, sys)
		}
		if err == nil { // the server slots the graph names, answered on the env (env_versions.slots)
			_, err = store.ProjectEnvChange(ctx, tx, "sw", "", sys, store.EnvChange{Slots: map[string]environment.SlotAnswer{"target": {Server: 1}, "playwright": {Server: 1}}, Note: "chaos soak: slots"})
		}
		if err == nil {
			_, err = store.GiveProjectWorkflow(ctx, tx, pid, "software", 0)
		}
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "chaos setup: the project, its env and its workflow:", err)
		os.Exit(1)
	}
	// the soak is about one project; the sample ones would only add noise to the board
	x(`UPDATE ao.projects SET archived_at=now() WHERE slug IN ('demo','second')`)
	fmt.Println("chaos setup: ok")
}

// chaosLauncher adds the container faults to the real podman launcher.
type chaosLauncher struct {
	*lfakes.StepRunner
	run, instance, podman string
	pool                  *pgxpool.Pool
}

// asks says whether this run ends by asking the owner (the H-ask fault, design 5.5): a share of the runs (ctl/ask-pct) that no other harness fault has taken, chosen by a hash of the run key so the
// script and the launcher agree.
func asks(run, runKey string) bool {
	h := hash(runKey)
	pct := ctlInt(run, "ask-pct")
	if pct <= 0 || int(h%1000)/10 < ctlInt(run, "harness-fault-pct") {
		return false // taken by a harness fault (same test as chaosScript's)
	}
	return int((h/7)%1000)/10 < pct
}

func hash(s string) uint64 { h := sha256.Sum256([]byte(s)); return binary.BigEndian.Uint64(h[:8]) }

func (c chaosLauncher) pod(args ...string) error {
	p := c.podman
	if p == "" {
		p = "podman"
	}
	return exec.Command(p, args...).Run()
}

// Prepare may leave a decoy behind: a container of the run's name that was created and never started (podman run killed between the two).
func (c chaosLauncher) Prepare(ctx context.Context, s contract.WakeSpec) (contract.WakeSpec, error) {
	s, err := c.StepRunner.Prepare(ctx, s)
	if err != nil {
		return s, err
	}
	if pct := ctlInt(c.run, "created-pct"); pct > 0 && rand.Intn(100) < pct && c.pod("container", "exists", s.Name) != nil {
		// a `podman run` cut short between create and start: the real container, made as the real start makes it, and not started
		if c.StepRunner.CreateOnly(ctx, s) == nil {
			if f, err := os.OpenFile(filepath.Join(c.run, "decoys.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666); err == nil {
				fmt.Fprintln(f, s.Name)
				f.Close()
			}
		}
	}
	return s, nil
}

func (c chaosLauncher) Start(ctx context.Context, s contract.WakeSpec) error {
	if pct := ctlInt(c.run, "start-fail-pct"); pct > 0 && rand.Intn(100) < pct {
		return errors.New("injected: podman run could not start the container")
	}
	if err := c.StepRunner.Start(ctx, s); err != nil {
		return err
	}
	if asks(c.run, s.RunKey) {
		// what the broker's ask_owner does while the run lives: ONE Inbox question for that run, nothing else (the fake harness then ends its turn: exit 0, no result, and the engine parks the card).
		// The key is the run's, so a run the engine starts again after a lost start writes it once.
		// (the same statement as the broker's askOwner: written only while the card is starting or running this run, the card's row held)
		c.pool.Exec(ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body, options)
			SELECT 'ask:'||r.run_key||':1', 'question', c.id, r.id, r.agent_id, 'May I go on with the change?', 'May I go on with the change?', '["yes","no"]'::jsonb
			FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE r.run_key=$1 AND r.status IN ('starting','running') AND c.state IN ('starting','running') FOR SHARE OF c
			ON CONFLICT (idempotency_key) DO NOTHING`, s.RunKey)
	}
	return nil
}

var harnessFaults = []string{"hang", "silent", "noresult", "garbage", "big", "lie", "partial", "oom", "enospc", "exit2", "exit10", "exit11", "exit12", "exit13", "exit15", "exit124", "exit143", "exit99"}

// chaosScript is the fake harness's script for one run: a few seconds of work, and for a share of the runs (ctl/harness-fault-pct) one of the faults of FAULTS.md,
// chosen by a hash of the run key so that the same run always behaves the same way.
func chaosScript(run string) func(contract.WakeSpec) []byte {
	return func(s contract.WakeSpec) []byte {
		h := hash(s.RunKey)
		m := map[string]any{"sleep": 1 + int(h%5), "events": 3}
		if pct := ctlInt(run, "harness-fault-pct"); pct > 0 && int(h%1000)/10 < pct {
			f := harnessFaults[int((h/1000)%uint64(len(harnessFaults)))]
			switch {
			case f == "hang":
				m["hang"] = true
				m["fault"] = "hang"
			case f == "noresult":
				m["result"] = false
				m["fault"] = "noresult"
			case strings.HasPrefix(f, "exit"):
				code, _ := strconv.Atoi(f[4:])
				m["exit"] = code
			default:
				m["fault"] = f
			}
			m["inject"] = f
		}
		// a run that is woken by the owner's answer meets a busy provider (exit 12, design 4.5: the card waits and tries again) for a share of the time (ctl/resume-wait-pct): park, answer, wait, resume
		if s.Verb == "deliver" && s.Message != "" && !s.Nudge && m["inject"] == nil {
			if pct := ctlInt(run, "resume-wait-pct"); pct > 0 && int((h/13)%100) < pct {
				m["exit"] = 12
			}
		}
		if asks(run, s.RunKey) && m["inject"] == nil {
			m["fault"] = "ask"
		}
		if v := ctlRead(run, "verdict-bug-pct"); v != "" {
			if p, _ := strconv.Atoi(v); p > 0 && int((h/100000)%100) < p {
				m["verdict"] = "bug"
			}
		}
		b, _ := json.Marshal(m)
		return b
	}
}

// fileConnector is the fake connector with its fault knob in a file.
type fileConnector struct {
	*fakes.Connector
	run string
}

func (c fileConnector) Call(ctx context.Context, project, verb string, in any) ([]byte, error) {
	mode := ctlRead(c.run, "connector-mode")
	c.Connector.Unverified, c.Connector.Unknown, c.Connector.PublishRefuse = mode == "unverified", mode == "unknown", mode == "refuse"
	c.Connector.Err = func(verb, key string) error {
		if mode == "err" {
			return errors.New("injected: the connector did not answer")
		}
		return nil
	}
	return c.Connector.Call(ctx, project, verb, in)
}

func chaosServe(ctx context.Context, pool *pgxpool.Pool) {
	run := os.Getenv("RUNDIR")
	os.MkdirAll(filepath.Join(run, "ctl"), 0o777)
	os.MkdirAll(filepath.Join(run, "files"), 0o777)
	inst := os.Getenv("INSTANCE")
	hooks := &engine.Hooks{At: func(ctx context.Context, tx pgx.Tx, point string, c engine.CardRef) {
		if pm := ctlInt(run, "slow-permille"); pm > 0 && point == "begin" && rand.Intn(1000) < pm {
			time.Sleep(time.Duration(ctlInt(run, "slow-ms")) * time.Millisecond)
		}
		switch point {
		case "before_commit", "after_start", "after_commit":
			if pm := ctlInt(run, "die-permille"); pm > 0 && rand.Intn(1000) < pm {
				fmt.Fprintf(os.Stderr, "%s engd: injected death at %s for %s\n", time.Now().Format("15:04:05.000"), point, c.Title)
				os.Exit(3)
			}
		}
	}}
	l := chaosLauncher{StepRunner: &lfakes.StepRunner{Step: launcher.Step{Podman: os.Getenv("PODMAN"), RunDir: run, Instance: inst}, Script: chaosScript(run)}, run: run, instance: inst, podman: os.Getenv("PODMAN"), pool: pool}
	cn := fileConnector{Connector: &fakes.Connector{Dir: filepath.Join(run, "connector")}, run: run}
	eng, err := engine.New(pool, engine.Deps{Launcher: l, Connector: cn, Branches: cn, Evidence: evidence.Checker{}, Notify: store.Notifier{}}, engine.Config{
		Workers: envInt("WORKERS", 4), TimeoutUnit: envDur("TIMEOUT_UNIT", time.Second),
		TxTimeout: envDur("TX_TIMEOUT", 15*time.Second), JanitorEvery: envDur("JANITOR_EVERY", 30*time.Second), Instance: inst, Hooks: hooks})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_, top, _ := store.Known(migrations.FS)
	srv := core.New(pool, top)
	srv.Revision = os.Getenv("REVISION")
	srv.SchemaAhead = func(c context.Context) (int, error) { return store.SchemaAhead(c, pool, top) }
	srv.Engine = func(c context.Context) any { return eng.Health(c) }
	work.Register(work.Deps{Core: srv, DB: pool, Eng: eng, Cards: &store.Cards{DB: pool, Files: filepath.Join(run, "files")}})
	hs := &http.Server{Addr: "127.0.0.1:" + os.Getenv("WEBPORT"), Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := hs.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Fprintln(os.Stderr, "engd chaos: web:", err)
			os.Exit(1)
		}
	}()
	fmt.Printf("%s engd chaos up pid=%d web=%s\n", time.Now().Format("15:04:05.000"), os.Getpid(), os.Getenv("WEBPORT"))
	eng.Run(ctx)
	fmt.Printf("%s engd chaos: shutting down (containers keep running)\n", time.Now().Format("15:04:05.000"))
	sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hs.Shutdown(sctx)
}

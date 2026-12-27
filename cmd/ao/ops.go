package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/alerts"
)

// startOps wires the owner's alerts (pkg/ops): the causes checked on one interval in this process, the notifier that pushes each new episode through the broker's /notify
// (the broker holds the ntfy token), and the alert list on the status page with Settings > Notifications. The watchdog that covers this process being dead is
// ops/watchdog/ao-watchdog, a user timer of ao_app (ops/units/ao-watchdog.timer).
//
//	ci                     the CI of record: the code host's runs of each project's base branch head, read through the project's connector (ops.CICause). How long a run may stay
//	                       unfinished is the owner's setting ci_stale_hours (Settings > Notifications; default ops.CIStale)
//	card_slow              a card stays in its stage more than card_slow_factor (Settings > Notifications; default ops.CardSlowFactor) times that stage's median stay in its project
//	backup, host_memory, host_units
//	                       the host causes (ops.Backup, ops.HostMemory, ops.FailedUnits, ops.BoxCheck). The backup's status file is AO_BACKUP_STATUS (default ops.BackupStatusPath), the box check's AO_BOXCHECK_STATUS (default ops.BoxCheckStatusPath).
//	                       Each cause has its phone switch in Settings > Notifications
//	AO_WATCHDOG_HEARTBEAT  the file the watchdog writes each run (app.env, shared with the watchdog's unit); empty: the watchdog is not configured, which is itself an alert
//	                       (watchdog.stale, "not configured"), since then a dead app reaches no one
func startOps(ctx context.Context, e core.Env, w *launcher.Walls) {
	st := ops.Store{DB: e.DB}
	adm := e.Admin.(broker.AdminClient)
	eng := e.Eng.(engine.Engine)
	op, _ := w.Broker.(*broker.Opener)
	p := ops.Probes{
		Disk: func(ctx context.Context) (int, int, error) {
			used, err := diskUsedPercent(e.RunDir)
			stop := 90 // readiness' own default when the setting is absent (pkg/ready host.go)
			var raw []byte
			if e.DB.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key='disk_stop_pct'`).Scan(&raw) == nil {
				json.Unmarshal(raw, &stop)
			}
			return used, stop, err
		},
		Vault: vaultUnsealed, Squid: w.ProxyUp, Memory: memoryUp,
	}
	if op != nil {
		p.Broker = op.Up
	}
	lg := log.New(os.Stderr, "", log.LstdFlags)
	ciLimit := func(ctx context.Context) time.Duration { return ciStale(ctx, e.DB) }
	wd := ops.Watchdog{Heartbeat: os.Getenv("AO_WATCHDOG_HEARTBEAT"), Started: time.Now()}
	slowFactor := func(ctx context.Context) float64 {
		var f float64
		if e.DB.QueryRow(ctx, `SELECT (value#>>'{}')::float FROM ao.settings WHERE key='card_slow_factor'`).Scan(&f) == nil && f > 0 {
			return f
		}
		return ops.CardSlowFactor
	}
	code := ciCode(e.DB, adm)
	causes := []ops.Cause{ops.EngineCause(eng.Health), ops.ReadinessCause(p), ops.CICause(code.Projects, func(ctx context.Context, slug string) (*connector.CIRuns, error) { return code.Read(ctx, slug, false) }, ciLimit, ops.CIEvery), wd.Cause(),
		ops.CardSlowCause(func(ctx context.Context) ([]ops.Stay, error) { return cardStays(ctx, e.DB) }, slowFactor),
		ops.Backup{Path: envOr("AO_BACKUP_STATUS", ops.BackupStatusPath), Started: time.Now()}.Cause(), ops.HostMemory{}.Cause(), ops.FailedUnits{}.Cause(),
		ops.BoxCheck{Path: envOr("AO_BOXCHECK_STATUS", ops.BoxCheckStatusPath), Started: time.Now()}.Cause()}
	go (&ops.Watch{Alerts: st, Log: lg, Causes: causes}).Run(ctx)
	go ops.ProviderLimits{Store: st, Log: lg}.Run(ctx)
	go ops.ScreenWaits{Store: st, Log: lg}.Run(ctx)
	imgLog := newDeputyImages(e.DB, imageRunner(e.DB, w)) // only its log is read: no build starts here
	go ops.ImageAlerts{Store: st, LogEnd: func(build int64) string { return buildLogEnd(imgLog.Run, build) }, Log: lg}.Run(ctx)
	pushConfig := func(ctx context.Context) (string, error) { st, err := adm.NotifyStatus(ctx); return st.Config, err }
	notSetUp := func(ctx context.Context) bool { st, err := adm.NotifyStatus(ctx); return err == nil && !st.Configured }
	go (&ops.Notifier{DB: e.DB, Send: adm, Log: lg, Config: pushConfig, NotSetUp: notSetUp}).Run(ctx)
	alerts.Register(e, st, wd)
}

// ciStale is how long a CI run may stay unfinished before it counts as stuck: the owner's setting ci_stale_hours, else ops.CIStale.
func ciStale(ctx context.Context, db *pgxpool.Pool) time.Duration {
	var h float64
	if db.QueryRow(ctx, `SELECT (value#>>'{}')::float FROM ao.settings WHERE key='ci_stale_hours'`).Scan(&h) == nil && h > 0 {
		return time.Duration(h * float64(time.Hour))
	}
	return ops.CIStale
}

// ciCode is how the app finds the projects whose CI the code host holds and reads it (ops.CICode), for the ci alert and the deputy-owner's get_ci alike.
func ciCode(db *pgxpool.Pool, adm broker.AdminClient) *ops.CICode {
	return &ops.CICode{List: ops.CodeProjects(db), Call: adm}
}

// cardStays are the stays of every placed card (store.CardStageStays, by the graph of its workflow version) for card_slow: a card's open stay is judged only while it is being worked
// (not in Backlog, Done or Blocked); its finished stays count toward the medians. An archived project's cards are left out: nothing works them.
func cardStays(ctx context.Context, db *pgxpool.Pool) ([]ops.Stay, error) {
	rows, err := db.Query(ctx, `SELECT c.id, p.prefix||'-'||c.no, p.slug, c.state, c.workflow_version_id, w.graph FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		JOIN ao.workflow_versions w ON w.id=c.workflow_version_id WHERE p.archived_at IS NULL`)
	if err != nil {
		return nil, err
	}
	type cardRow struct{ key, project, state string }
	cards, graphs, byVersion := map[int64]cardRow{}, map[int64]*graph.Graph{}, map[int64]*graph.Graph{}
	var ids []int64
	for rows.Next() {
		var id, wfv int64
		var c cardRow
		var raw []byte
		if err := rows.Scan(&id, &c.key, &c.project, &c.state, &wfv, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		if _, ok := byVersion[wfv]; !ok {
			byVersion[wfv], _ = graph.Parse(raw) // a graph that does not parse gives its cards no stays
		}
		cards[id], graphs[id] = c, byVersion[wfv]
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	all, err := store.CardStageStays(ctx, db, ids, func(id int64) *graph.Graph { return graphs[id] })
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var out []ops.Stay
	for id, stays := range all {
		c := cards[id]
		for i, s := range stays {
			open := s.To.IsZero()
			if open && (i != len(stays)-1 || c.state == "idle" || c.state == "done" || c.state == "blocked") {
				continue
			}
			to := s.To
			if open {
				to = now
			}
			out = append(out, ops.Stay{Card: c.key, Project: c.project, Stage: s.Name, Seconds: to.Sub(s.From).Seconds(), Open: open})
		}
	}
	return out, nil
}

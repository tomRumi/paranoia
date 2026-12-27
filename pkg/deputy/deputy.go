// Package deputy is the deputy-owner's check that Done is done (backlog I1.6, decision D7): a watcher that reads the cards (no engine change) queues one check per card and placement
// that reached Done, starts at most Cap of them at a time, each in its own read-only deputy-owner run in the card's project environment, and the run's verdict comes back as the
// run's typed result (submit_result), which this package records when the run ends (design fn-projenv 7, Q1 (a)). The owner rule holds by code: nothing is
// stored as a pass without a reading the product made itself (an observed request to the project's host, or the product's own evidence rows); a pass without it is stored as
// cannot_check, in words. A recorded verdict never changes; a new look is a new attempt with its own run. A fail or a check that could not be made raises an alert.
package deputy

import (
	"agent_orchestrator/pkg/cut"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/ops"
)

// Agent is the name of the deputy-owner.
const Agent = "deputy-owner"

// Setting is the setting that lets the watcher start checks on its own on an anthropic_oauth provider (decision D5: default true, shown and edited in Settings).
const Setting = "allow_unattended_oauth"

// Since is the setting that holds when the checks were installed: the watcher checks the cards done since; older ones wait for Check all.
const Since = "deputy_checks_since"

// Alert and Alerts are pkg/ops's: the checks raise and resolve through the owner's alert list (ops.Store in cmd/ao, MemAlerts in tests).
type (
	Alert  = ops.Alert
	Alerts = ops.Alerts
)

// Checks queues, starts and records the deputy-owner's checks.
type Checks struct {
	DB       *pgxpool.Pool
	R        *chat.Runner
	Alerts   Alerts
	Observer Observer // nil: no request can be observed, so no web pass is stored
	Cap      int      // checks in flight at once; default 2
	// ClaimWait is how long after a check run's end a claimed web pass waits for the proxy log to be read; then it is cannot_check in words. Default 10 minutes.
	ClaimWait time.Duration
	Now       func() time.Time // nil: the clock (tests set it)
	mu        sync.Mutex       // one Tick at a time: the cap is counted and filled under it
	wg        sync.WaitGroup
	lifeOnce  sync.Once
	life      context.Context // the follow of the check runs in flight; Stop ends it
	stop      context.CancelFunc
}

// Wait waits for the check runs in flight (tests).
func (c *Checks) Wait() { c.wg.Wait() }

func (c *Checks) lifeCtx() context.Context {
	c.lifeOnce.Do(func() { c.life, c.stop = context.WithCancel(context.Background()) })
	return c.life
}

// Stop is the app stopping: the check runs in flight are no longer followed (their runs stay live; Recover at the next start records them) and Stop returns when every follow has
// ended. A check started by a request (Check now) is followed beyond that request, until Stop.
func (c *Checks) Stop() {
	c.lifeCtx()
	c.stop()
	c.wg.Wait()
}

// RunKey is the one key of an attempt of the check of a card in a placement: a second start of it starts nothing.
func RunKey(cardUID string, placement, attempt int) string {
	return fmt.Sprintf("deputy-check:%s:p%d:a%d", cardUID, placement, attempt)
}

// NoEnv is the one SQL test of a project (alias p) whose checks are off: it has no environment of its own, so a check of its cards has nowhere to run (OffLine).
const NoEnv = `NOT EXISTS (SELECT 1 FROM ao.envs e WHERE e.project_id=p.id)`

// Caller is the run that calls a deputy-owner tool, as the broker's gateway names it (the X-AO-Run header, trusted behind the per-boot token).
type Caller struct {
	RunID int64
	Kind  string // chat or check
	// OpenEgress: the run has open egress (runs.open_egress: the deputy-owner's typed chat turn whose container holds no key), or would have had it were its session not about a project
	// (runs.writes_held). So its writes are proposals the owner confirms (pkg/deputy Proposals).
	OpenEgress bool
	// ResearchMarked: the run has received a research answer (runs.research_marked, pkg/chat: in this turn, or earlier in its chat). Its writes of a held class wait for the owner's Do it
	// (slice 10C, pkg/deputy/tools Call), whatever its egress.
	ResearchMarked bool
	// Asked: the owner typed this turn (runs.attended): its moves are on the owner's word, not the deputy-owner's own.
	Asked bool
	// Project: the run was woken for this one project (its chat's runs_project_id), and acts on nothing else; 0: any other run. Slug is that project's.
	Project int64
	Slug    string
	// ChatID is the run's chat (0: none). Decides: it decides memory notes (chats.decides_notes), and does nothing else.
	ChatID  int64
	Decides bool
	// Look: the run was started for open alerts (chats.looks_at_alerts, pkg/deputy/looks).
	Look bool
	// Curates: the step of a memory curation run, "decide" or "merge" (chats.curates_step); it has that step's one tool and nothing else.
	Curates string
}

// CallerOf is the ONE rule for who may use the deputy-owner's tools: a live run of the deputy-owner with no card. Any other run (a card run, another agent's, an ended one) is refused.
func CallerOf(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, runID int64) (Caller, error) {
	var agent, kind, status string
	var card *int64
	var attended, marked, typed bool
	var bound, chatID int64
	var slug string
	var decides, look bool
	var curates string
	err := db.QueryRow(ctx, `SELECT a.name, r.kind, r.status, r.card_id, r.open_egress OR r.writes_held, r.research_marked, r.attended, coalesce(ch.runs_project_id,0), coalesce(p.slug,''), coalesce(ch.id,0), coalesce(ch.decides_notes,false), coalesce(ch.curates_step,''), coalesce(ch.looks_at_alerts,false)
		FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id LEFT JOIN ao.chats ch ON ch.id=r.chat_id LEFT JOIN ao.projects p ON p.id=ch.runs_project_id WHERE r.id=$1`, runID).
		Scan(&agent, &kind, &status, &card, &attended, &marked, &typed, &bound, &slug, &chatID, &decides, &curates, &look)
	if errors.Is(err, pgx.ErrNoRows) || runID == 0 {
		return Caller{}, fmt.Errorf("refused: the call names no run of this app")
	} else if err != nil {
		return Caller{}, err
	}
	if agent != Agent || card != nil || (kind != "chat" && kind != "check") {
		return Caller{}, fmt.Errorf("refused: these tools serve the deputy-owner's own chat and check runs only, not run R-%d (%s, %s)", runID, agent, kind)
	}
	if status != "starting" && status != "running" {
		return Caller{}, fmt.Errorf("refused: run R-%d has ended (%s)", runID, status)
	}
	return Caller{RunID: runID, Kind: kind, OpenEgress: attended, ResearchMarked: marked, Asked: typed, Project: bound, Slug: slug, ChatID: chatID, Decides: decides, Curates: curates, Look: look}, nil
}

type card struct {
	id, project      int64
	uid, title, slug string
	keyStr           string
	placement        int
	state            string
	slotOff          bool // the project has no environment (NoEnv)
}

func (c *Checks) card(ctx context.Context, key string) (card, error) {
	k := card{keyStr: key}
	err := c.DB.QueryRow(ctx, `SELECT c.id, p.id, c.uid::text, c.title, p.slug, c.placement_seq, c.state, `+NoEnv+` FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		WHERE p.prefix||'-'||c.no=$1`, key).Scan(&k.id, &k.project, &k.uid, &k.title, &k.slug, &k.placement, &k.state, &k.slotOff)
	if errors.Is(err, pgx.ErrNoRows) {
		return k, fmt.Errorf("there is no card %s", key)
	}
	if err == nil && k.state != "done" {
		err = fmt.Errorf("%s is not Done; the deputy-owner checks a card that reached Done", key)
	}
	return k, err
}

func (k card) key() string { return k.keyStr }

func (c *Checks) actor(ctx context.Context, name string) int64 {
	var id int64
	c.DB.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name=$1`, name).Scan(&id)
	return id
}

func hostOf(u string) string {
	p, err := url.Parse(strings.TrimSpace(u))
	if err != nil {
		return ""
	}
	return strings.ToLower(p.Hostname())
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return cut.At(s, n) + "..."
}

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/blockfix"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/hold"
	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/progress"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/runlimit"
	"agent_orchestrator/pkg/store"
)

// runPlan is what a run needs from its node: an agent step, or the approver of an agent gate.
type runPlan struct {
	kind  string // step or gate_review
	agent string
	mode  string
}

func (e *eng) agentTick(ctx context.Context, tx Tx, c *card, g *graph.Graph, n *graph.Node) error {
	ac := n.Cfg
	if ac.Mode == "rw" && e.holdForPlaces(tx, c) { // before the WIP place: a card that waits for another holds none
		return nil
	}
	// a way back that passes by the stage node (a red CI at the publish) takes the stage's WIP place here
	if !e.takeStagePlace(tx, c, g, n) {
		return nil
	}
	// design 4.6: a node that writes takes a restore point before its first wake in a placement. The key is per placement and node, so a send-back round reuses it.
	if ac.RestorePoint && c.Connector != nil && !e.ensureRestorePoint(tx, c, c.restoreKey(n.ID), "step "+ac.Name) {
		return nil
	}
	return e.startRun(ctx, tx, c, g, n, runPlan{kind: "step", agent: ac.Agent, mode: ac.Mode})
}

// chip is the card's one-line status while its run is under way, "<Starting|Running>: <agent - step>" ("Reviewing: <gate>" for a gate's run): one place for all writers.
func chip(verb, kind, agent, node string) string {
	if kind == "gate_review" {
		if verb == "Running" {
			verb = "Reviewing"
		}
		return verb + ": " + node
	}
	return verb + ": " + agent + " - " + node
}

// setting reads a number from settings (the GUI's table), with the default when no row exists.
func setting(tx Tx, key string, def int) int {
	var v *int
	err := tx.QueryRow(tx.ctx, `SELECT (value #>> '{}')::int FROM ao.settings WHERE key=$1`, key).Scan(&v)
	if err != nil && err != pgx.ErrNoRows {
		panic(err)
	}
	if v == nil {
		return def
	}
	return *v
}

func settingBool(tx Tx, key string) bool {
	var v *bool
	err := tx.QueryRow(tx.ctx, `SELECT (value #>> '{}')::boolean FROM ao.settings WHERE key=$1`, key).Scan(&v)
	if err != nil && err != pgx.ErrNoRows {
		panic(err)
	}
	return v != nil && *v
}

func (e *eng) wait(tx Tx, c *card, state, detail string, d time.Duration) {
	if c.beside { // on a Checks step one tick decides the card's state from all its checks (checkstep.go)
		c.waited = &waiting{state, detail, d}
		return
	}
	tx.X(`UPDATE ao.cards SET state=$2, state_detail=$3, waiting_since=coalesce(waiting_since, now()), due_at=now()+$4::interval WHERE id=$1`, c.ID, state, detail, secs(d))
}

// startRun: take a slot, write the runs row with its whole provenance, start the container (design 4.5, "prepare" and "wake").
func (e *eng) startRun(ctx context.Context, tx Tx, c *card, g *graph.Graph, n *graph.Node, pl runPlan) error {
	if e.retake(tx, c, g, n) { // before the pause and the slots: no agent starts
		return nil
	}
	if !c.Active || settingBool(tx, "paused") {
		e.wait(tx, c, "waiting_infra", "Paused: no new agent starts until the switch is turned off", 30*time.Second)
		return nil
	}
	if !e.slotFree(ctx, tx, c, pl.agent) {
		return nil
	}
	// provenance: the current versions, resolved now, written once. What is missing blocks the card with words.
	stop := func(f string, a ...any) error { e.cannotStart(tx, c, fmt.Sprintf(f, a...), nil); return nil }
	var agentID, avID, providerID int64
	var model, family, effort, harnessName string
	err := tx.QueryRow(tx.ctx, `SELECT a.id, av.id, av.provider_id, av.model, coalesce(av.model_family,''), av.effort, av.harness_name FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name=$1 AND a.archived_at IS NULL`, pl.agent).
		Scan(&agentID, &avID, &providerID, &model, &family, &effort, &harnessName)
	if err == pgx.ErrNoRows {
		return stop("Agent %q does not exist or has no saved version.", pl.agent)
	} else if err != nil {
		panic(err)
	}
	var ok bool
	if model, ok = e.pickModel(tx, c, providerID, model, family); !ok {
		return nil
	}
	// the project's own env, its current version now (design fn-projenv 4): a version saved later applies from the next run, never to this one
	var evID int64
	var digest *string
	if err := tx.QueryRow(tx.ctx, `SELECT ev.id, ev.image_digest FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.project_id=$1`, c.Project).Scan(&evID, &digest); err == pgx.ErrNoRows {
		return stop("The project has no environment. Give it one on the project's Environment tab, then Re-run.")
	} else if err != nil {
		panic(err)
	}
	if digest == nil || *digest == "" {
		return stop("The image of the project's environment has no recorded digest; a run refuses without one.")
	}
	var hvID int64
	var contractOK *time.Time
	if tx.QueryRow(tx.ctx, `SELECT id, contract_ok_at FROM ao.harness_versions WHERE name=$1 AND is_current`, harnessName).Scan(&hvID, &contractOK) != nil {
		return stop("Harness %q is not installed.", harnessName)
	}
	if contractOK == nil {
		return stop("Harness %q has not passed the contract test; agents cannot use it yet.", harnessName)
	}
	var attempt int
	round := c.totalRounds()
	prefix := fmt.Sprintf("card:%s:p%d:%s:g%d:a", c.UID, c.Placement, n.ID, round)
	tx.Q1(`SELECT count(*)+1 FROM ao.runs WHERE card_id=$1 AND run_key LIKE $2`, []any{c.ID, prefix + "%"}, &attempt)
	runKey := fmt.Sprintf("%s%d", prefix, attempt)
	phase := "work"
	if e.d.Ready != nil {
		phase = "ready" // proven ready first, in a launch of its own (launchTick)
	}
	if err := hold.Probe(tx.ctx, tx, providerID, hold.Backoff(tx.ctx, tx), time.Now()); err != nil {
		panic(err)
	}
	tx.X(`INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode,
			agent_version_id, common_version_id, project_instr_ver_id, goals_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id,
			provider_id, model, effort, container_name, slot_pool)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$19,'starting',$9,$10,
			(SELECT id FROM ao.instruction_versions WHERE project_id IS NULL ORDER BY version DESC LIMIT 1),
			(SELECT id FROM ao.instruction_versions WHERE project_id=$3 ORDER BY version DESC LIMIT 1),
			(SELECT g.id FROM ao.goals_versions g JOIN ao.projects p ON p.id=g.project_id WHERE g.project_id=$3 AND btrim(p.goals)<>'' ORDER BY g.version DESC LIMIT 1), -- goals cleared: no version, readiness refuses
			$11,$12,$13,$14,$15,$16,$17,$18,'agents')`,
		runKey, pl.kind, c.Project, c.ID, agentID, n.ID, c.Stage, attempt, pl.mode, avID, c.WFV, evID, *digest, hvID, providerID, model, effort, containerName(runKey), phase)
	// The container is NOT started here: podman run can hang, and a transaction that waits for it holds this card's row and the slot counter's advisory lock for as
	// long. The commit ends this transition; the launch tick starts the container with no lock held. A crash in between leaves a 'starting' row, launched again by name.
	tx.X(`UPDATE ao.cards SET state='starting', state_detail=$2, waiting_since=NULL, due_at=now() WHERE id=$1`, c.ID, chip("Starting", pl.kind, pl.agent, n.Cfg.Name))
	c.State = "starting"
	return nil
}

// slotFree says whether a run of this agent may start now; else the card waits, for its provider or for a slot (design 4.7).
func (e *eng) slotFree(ctx context.Context, tx Tx, c *card, agent string) bool {
	// slots: counted under an advisory lock, read at each try (design 4.7)
	if !naive.On("slotlock") { // A10: the slot count is read without the lock that serialises it
		tx.X(`SELECT pg_advisory_xact_lock(727002)`)
	}
	if e.heldBack(tx, c, agent) { // under the same lock: of the cards waiting for a hold without a time, one goes first
		return false
	}
	var global, proj int
	tx.Q1(`SELECT count(*) FILTER (WHERE slot_pool='agents'), count(*) FILTER (WHERE slot_pool='agents' AND project_id=$1) FROM ao.runs WHERE status IN ('starting','running')`, []any{c.Project}, &global, &proj)
	e.hook(ctx, tx, "slots_counted", c)
	maxG := setting(tx, "max_agents_global", 3)
	ahead, own := aheadForSlot(tx, c)
	if global+ahead >= maxG || proj+own >= c.MaxAgents {
		e.wait(tx, c, "waiting_slot", slotWords(global, maxG, proj, c.MaxAgents), 30*time.Second)
		return false
	}
	return true
}

type liveRun struct {
	ID        int64
	Key, Name string
	Kind      string
	Agent     string
	Provider  string
	Model     string
	StartedAt *time.Time
}

// pickModel is the model id the run gets; false when there is none, and the card is then blocked with the reason.
func (e *eng) pickModel(tx Tx, c *card, providerID int64, model, family string) (string, bool) {
	picked, err := store.RunModel(tx.ctx, tx, providerID, model, family)
	if err == nil {
		return picked, true
	}
	var no contract.Refusal
	if !errors.As(err, &no) {
		panic(err)
	}
	fix := modelsFix(tx, providerID)
	e.cannotStart(tx, c, no.Error(), &fix)
	return "", false
}

// cannotStart is a run that nothing can start: the card is blocked, or on a Checks step that one check is noted as open (startChecks) and the others go on.
func (e *eng) cannotStart(tx Tx, c *card, why string, fix *ready.Fix) {
	if c.beside {
		c.cant = &cantStart{why, fix}
		return
	}
	e.block(tx, c, "INFRA", why)
	if fix != nil {
		e.blockedFix(tx, c, *fix)
	}
}

// modelsFix is the Models page of the provider, as a block's fix.
func modelsFix(tx Tx, providerID int64) ready.Fix {
	var name string
	tx.Q1(`SELECT name FROM ao.providers WHERE id=$1`, []any{providerID}, &name)
	href, label := blockfix.ModelsPage(name)
	return ready.Fix{Href: href, Label: label}
}

func (e *eng) currentRun(tx Tx, c *card, node string) *liveRun {
	var r liveRun
	err := tx.QueryRow(tx.ctx, `SELECT r.id, r.run_key, r.container_name, r.kind, a.name, p.name, r.model, r.started_at FROM ao.runs r
		JOIN ao.agents a ON a.id=r.agent_id JOIN ao.providers p ON p.id=r.provider_id
		WHERE r.card_id=$1 AND r.node_id=$2 AND r.status='running' ORDER BY r.id DESC LIMIT 1`, c.ID, node).Scan(&r.ID, &r.Key, &r.Name, &r.Kind, &r.Agent, &r.Provider, &r.Model, &r.StartedAt)
	if err == pgx.ErrNoRows {
		return nil
	} else if err != nil {
		panic(err)
	}
	return &r
}

// watch is the tick of a running card: it asks for one look at the container (podman answers an inspect in milliseconds, so the bound is short) and applies what
// classify decides. A card that says running with no live run goes back to ready, and the node starts a fresh run.
func (e *eng) watch(x Tx, c *card, g *graph.Graph, n *graph.Node) {
	r := e.currentRun(x, c, n.ID)
	if r == nil {
		x.X(`UPDATE ao.cards SET state='ready', due_at=now() WHERE id=$1`, c.ID)
		return
	}
	c.ask = &call{
		do: func(ctx context.Context) (any, error) { return e.lookAt(ctx, c, r) },
		apply: func(x Tx, c *card, res any, err error) error {
			l, _ := res.(look)
			return e.applyOutcome(x, c, g, n, r, l, err)
		},
	}
}

// lookAt is one look at a run's container, with what has to happen off the lock when it is found hung, done or exited.
func (e *eng) lookAt(ctx context.Context, c *card, r *liveRun) (look, error) {
	ictx, cancel := context.WithTimeout(ctx, min(e.cfg.TxTimeout/2, 3*time.Second))
	defer cancel()
	at := time.Now() // the look, taken before podman answers: the run is judged by the time it was looked at, not by the time the answer is committed
	st, err := e.d.Launcher.Inspect(ictx, r.Name)
	l := look{st: st, at: at}
	if err == nil && st.Exists && st.Status != "exited" { // the two limits of a run (pkg/progress): no progress for N minutes, or the horizon
		clean := func(line string) (string, error) { return store.CleanQuote(ctx, e.d.Redact, e.d.Mask, r.Key, line) }
		if v, perr := progress.Check(ctx, e.pool, e.cfg.TimeoutUnit, r.ID, clean); perr != nil {
			e.lastErr.Store("progress: " + perr.Error()) // not knowing is not a reason to end a run: it is looked at again
		} else if v.Hung {
			l.hung, l.hungTag = v.Words, v.Tag
		} else if v.Done {
			e.endWithResult(ctx, c.Project, c.ID, r, v.Words) // it is read as ended by the next look
		}
	}
	if err == nil && st.Exists && st.Status == "exited" {
		// The run's ending includes its work: what an rw run committed goes into the project's repository now, with no lock held and before the transaction that moves the card on.
		// Nothing wakes the next agent ahead of it, and a take-back that fails or runs out of time is part of what this look saw (classify blocks the card with it).
		if l.tookBack = e.d.Launcher.TakeWorkBack(ctx, r.Name); l.tookBack != nil && ctx.Err() != nil {
			l.tookBack = fmt.Errorf("%w (%v)", ctx.Err(), l.tookBack) // the step's time ran out: classify says so in words
		}
	}
	return l, err
}

// resultTaken is the history row of a run the engine stopped because it had handed in its result and was only left open (pkg/progress Done). The row is written before the stop, so a look
// after a restart of the app still reads the exit as the engine's doing.
const resultTaken = "run.ended_with_result"

func (e *eng) endWithResult(ctx context.Context, project, card int64, r *liveRun, why string) {
	if _, err := e.pool.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,run_id,summary) SELECT $1::bigint,'run',$2::text,$3::bigint,$4::bigint,$5::bigint,$6::text
		WHERE NOT EXISTS (SELECT 1 FROM ao.history WHERE run_id=$5 AND action=$2)`, e.sys, resultTaken, project, card, r.ID, cut.Keep(r.Agent+"'s run is ended with its result taken: "+why)); err != nil {
		e.lastErr.Store("progress: " + err.Error())
		return
	}
	const grace = 10 * time.Second // the harness writes its report in it
	sctx, cancel := context.WithTimeout(ctx, e.cfg.TxTimeout+grace)
	defer cancel()
	if err := e.d.Launcher.Stop(sctx, r.Name, grace); err != nil {
		e.lastErr.Store("stop: " + err.Error()) // the next look asks again
	}
}

func (e *eng) endedWithResult(tx Tx, run int64) bool {
	var ended bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.history WHERE run_id=$1 AND action=$2)`, []any{run, resultTaken}, &ended)
	return ended
}

// look is what one inspect saw and when it was asked, and, for a container that had exited, whether its work could be taken back (nil: it was, or there was none to take).
type look struct {
	st       contract.ContainerState
	at       time.Time
	tookBack error
	hung     string // the words of pkg/progress when it found the run to stop (no progress, or past the horizon), else ""
	hungTag  string // the card's Blocked tag for it
}

// applyOutcome does what classify decided, in the card's transaction: the run's ending through endRun, the block through block, the retry rule (design 4.5) once. at is the time of the look.
func (e *eng) applyOutcome(tx Tx, c *card, g *graph.Graph, n *graph.Node, r *liveRun, l look, asked error) error {
	st := l.st
	if asked == nil && st.Status == "exited" && handedIn(st.Result) && e.endedWithResult(tx, r.ID) { // stopped by this engine: the ending is its own, not a fault from outside
		st.ExitCode, st.OOMKilled = 0, false
	}
	o := classify(seen{run: r, st: st, asked: asked, now: l.at, grace: e.cfg.StartGrace, node: n.Cfg.Name, question: e.hasOpenQuestion(tx, r, st, asked), research: e.hasResearch(tx, r, st, asked), tookBack: l.tookBack, hung: l.hung, hungTag: l.hungTag, refusal: e.configRefusal(tx, r, st, asked), slug: c.Slug, disk: diskHit(tx, r.ID)})
	if o.end != nil {
		var exited *contract.ContainerState
		if o.exit {
			exited = &st
		}
		e.endRun(tx, r.ID, r.Name, o.end.status, o.end.tag, o.end.reason, exited)
		if exited != nil {
			e.sessionNote(tx, c, r, st.Report)
			if err := store.RecordHarnessReceived(tx.ctx, tx, r.ID, st.Received, e.d.Redact); err != nil { // what the harness says it was given (design v3 M4 §6.3), beside the launcher's half: the run page compares both with the plan
				panic(err)
			}
			if l.tookBack == nil { // the record the trash sweep reads: this run's work is in the repository (or there was none)
				tx.X(`UPDATE ao.runs SET work_back_at=now() WHERE id=$1`, r.ID)
			}
		}
	}
	if o.limit != nil && o.end != nil {
		e.recordLimit(tx, r.ID, *o.limit)
	}
	o.hold = e.holdAfter(tx, r, st, o, asked)
	if g.ChecksStepOf(n.ID) != nil {
		e.followCheck(tx, c, n, r, o)
		return nil
	}
	return e.follow(tx, c, g, n, r, o, asked)
}

// follow does what comes after a run's ending: the card's side of an outcome.
func (e *eng) follow(tx Tx, c *card, g *graph.Graph, n *graph.Node, r *liveRun, o outcome, asked error) error {
	switch o.then {
	case thenPoll:
		tx.X(`UPDATE ao.cards SET due_at=now()+$2::interval, state_detail=$3 WHERE id=$1`, c.ID, secs(e.cfg.RunPoll), chip("Running", r.Kind, r.Agent, n.Cfg.Name))
	case thenAsk: // the card says why it waits and is looked at again soon; it comes back by itself when podman does, and no attempt of the card is burned
		tx.X(`UPDATE ao.cards SET state_detail=$2, due_at=now()+$3::interval WHERE id=$1`, c.ID, podmanWaiting(asked), secs(podmanRetry))
	case thenRetry:
		if e.retryLeft(tx, c, r, n) {
			e.hist(tx, 0, "run", "run.retry", c, r.ID, o.note)
			tx.X(`UPDATE ao.cards SET state='ready', state_detail='', due_at=now()+interval '2 seconds' WHERE id=$1`, c.ID)
			return nil
		}
		e.blockRun(tx, c, o)
	case thenBlock:
		e.blockRun(tx, c, o)
	case thenNudge:
		if e.nudgeLeft(tx, c, r.Key) {
			e.histNudge(tx, c, r.ID, "ended its turn with no result submitted, asking once", "")
			tx.X(`UPDATE ao.cards SET state='ready', state_detail='', due_at=now()+interval '2 seconds' WHERE id=$1`, c.ID)
			return nil
		}
		e.block(tx, c, o.tag, strings.Replace(o.why, "(no verdict).", "(no verdict), though it was asked once to submit one.", 1))
	case thenWait:
		if o.hold != nil {
			now := time.Now()
			e.wait(tx, c, "waiting_provider", o.hold.Words(now), holdLook(*o.hold, now))
			return nil
		}
		back := time.Duration(setting(tx, "backoff_minutes", 5)) * time.Minute
		e.wait(tx, c, "waiting_provider", strings.TrimSpace(fmt.Sprintf("Provider waiting: %s, retry at %s. %s", r.Provider, time.Now().Add(back).Format("15:04"), o.why)), back)
	case thenPark:
		e.park(tx, c, r)
	case thenResearch:
		e.parkResearch(tx, c, r)
	case thenAdvance:
		e.hist(tx, 0, "run", "run.finished", c, r.ID, fmt.Sprintf("%s finished: %s", r.Agent, o.verdict))
		if r.Kind == "gate_review" {
			return e.agentVerdict(tx.ctx, tx, c, g, n, verdict{v: o.verdict, summary: o.summary, run: r.ID, ok: true})
		}
		to, _ := g.NextOf(n.ID)
		return e.enter(tx, c, g, to)
	}
	return nil
}

// blockRun blocks the card after a run, with the page that fixes the stop when the outcome names one.
func (e *eng) blockRun(tx Tx, c *card, o outcome) {
	e.block(tx, c, o.tag, o.why)
	if o.fix != nil {
		e.recordFix(tx, c, ready.Report{Problems: []ready.Problem{{Fix: o.fix}}})
	}
}

// recordLimit stores the limit a run reached: its size from the run's own environment version, and the tool call with the run's secrets taken out once more (no call when that cannot be done).
func (e *eng) recordLimit(tx Tx, run int64, h runlimit.Hit) {
	var key, mem string
	var pids int
	tx.Q1(`SELECT r.run_key, v.memory, v.pids FROM ao.runs r JOIN ao.env_versions v ON v.id=r.env_version_id WHERE r.id=$1`, []any{run}, &key, &mem, &pids)
	if h.Pids {
		h.PidsMax = pids
	}
	if h.Memory {
		h.MemoryMax = mem
	}
	if h.LastCall != "" {
		call, err := store.CleanQuote(tx.ctx, e.d.Redact, e.d.Mask, key, h.LastCall)
		if err != nil {
			call = ""
		}
		h.LastCall = runlimit.OneLine(call)
	}
	raw, err := json.Marshal(h)
	if err != nil {
		panic(err)
	}
	tx.X(`UPDATE ao.runs SET limit_hit=coalesce(limit_hit, '{}'::jsonb) || $2::jsonb WHERE id=$1`, run, string(raw))
}

// sessionNote puts the harness's remark about the conversation on the card (slice-3 review, finding 1): a run woken to continue an earlier conversation that its harness did not hold started
// a new one and says so in its report (session_note). The report is a file the agent could write, so only a single line of bounded length is taken.
func (e *eng) sessionNote(tx Tx, c *card, r *liveRun, report json.RawMessage) {
	var rep struct {
		Note string `json:"session_note"`
	}
	if len(report) == 0 || json.Unmarshal(report, &rep) != nil {
		return
	}
	if note := strings.Join(strings.Fields(rep.Note), " "); note != "" {
		e.hist(tx, 0, "run", "run.session", c, r.ID, cut.Keep(note))
	}
}

// configRefusal: a harness that exited 13 may have done so because the broker refused its submit for the project's configuration. The broker recorded that as a typed problem on the run
// (history run.refused, after = the problem); it is looked for only for exit 13, the one exit a retry would repeat. nil: none.
func (e *eng) configRefusal(tx Tx, r *liveRun, st contract.ContainerState, asked error) *ready.Problem {
	if asked != nil || !st.Exists || st.Status != "exited" || st.ExitCode != 13 {
		return nil
	}
	var raw []byte
	if err := tx.QueryRow(tx.ctx, `SELECT after FROM ao.history WHERE run_id=$1 AND action='run.refused' ORDER BY id DESC LIMIT 1`, r.ID).Scan(&raw); err != nil {
		return nil
	}
	var p ready.Problem
	if json.Unmarshal(raw, &p) != nil || p.Text == "" {
		return nil
	}
	return &p
}

// hasOpenQuestion: a run that exited 0 (or whose result stands, mayHaveAsked) may have ended its turn by asking the owner. The question is the Inbox row the broker wrote for this run (ask_owner writes that and nothing
// else); it is looked for only when the run ended well, which is the only time it matters.
func (e *eng) hasOpenQuestion(tx Tx, r *liveRun, st contract.ContainerState, asked error) bool {
	if asked != nil || !st.Exists || st.Status != "exited" || !mayHaveAsked(st.ExitCode, st.Report) {
		return false
	}
	var open bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.inbox_items WHERE run_id=$1 AND kind='question' AND status='open')`, []any{r.ID}, &open)
	return open
}

// park holds a card whose agent asked the owner and ended its turn (design 5.5): the run is `parked` (its slot is free, its container goes), the card waits for the owner in
// waiting_owner with the question as its chip, and holds no WIP place. The engine does nothing with it until a person acts on it.
func (e *eng) park(tx Tx, c *card, r *liveRun) {
	var title, question string // the title is the chip, cut for the screen; the history row holds the whole question
	tx.Q1(`SELECT title, coalesce(nullif(body,''), title) FROM ao.inbox_items WHERE run_id=$1 AND kind='question' AND status='open' ORDER BY id DESC LIMIT 1`, []any{r.ID}, &title, &question)
	tx.X(`UPDATE ao.cards SET state='waiting_owner', state_detail=$2, waiting_since=coalesce(waiting_since, now()), due_at=NULL WHERE id=$1`, c.ID, "Waiting for you: "+title)
	e.hist(tx, 0, "run", "run.parked", c, r.ID, "asked the owner: "+question)
	e.setAside(tx, c)
}

// seriesCount counts the history rows of one action in this card's series of runs: this placement, node and round, which a rate-limit wait or a Re-run adds runs to without
// starting a new series. The one definition of "series"; the budgets below are two questions asked of it.
func seriesCount(tx Tx, cardID int64, action, runKey string) int {
	var used int
	tx.Q1(`SELECT count(*) FROM ao.history h JOIN ao.runs q ON q.id=h.run_id WHERE h.action=$3 AND q.card_id=$1 AND q.run_key LIKE regexp_replace($2, ':a[0-9]+$', '') || ':a%'`, []any{cardID, runKey, action}, &used)
	return used
}

// retryLeft says whether the node may retry an infrastructure failure again. node.retries (design 4.5) belongs to exit 13, 137 and a container that never started:
// it counts the retries made in the series, not the runs.
func (e *eng) retryLeft(tx Tx, c *card, r *liveRun, n *graph.Node) bool {
	return seriesCount(tx, c.ID, "run.retry", r.Key) < retriesOf(n)
}

// nudgeLeft says whether the series has not yet been asked to submit its result: one nudge, then the card is Blocked in words (design 5.5, M5.2).
func (e *eng) nudgeLeft(tx Tx, c *card, runKey string) bool {
	return seriesCount(tx, c.ID, "run.nudge", runKey) == 0
}

// histNudge records the one nudge of a series on the run it follows. text is what the agent is told when it is woken; empty means the standard request for a result (nudgeText), which is
// what the launch uses when the row carries none.
func (e *eng) histNudge(tx Tx, c *card, run int64, summary, text string) {
	var after any
	if text != "" {
		after, _ = json.Marshal(map[string]string{"text": text})
	}
	tx.X(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,run_id,summary,after) VALUES ($1,'run','run.nudge',$2,$3,$4,$5,$6)`, e.sys, c.Project, c.ID, run, summary, after)
}

func retriesOf(n *graph.Node) int {
	if n.Type == graph.Agent {
		return n.Cfg.Retries
	}
	return 0
}

func nilJSON(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	return []byte(b)
}

// Package chat runs the turns of an agent that are not card work: a chat turn (kind 'chat') and a deputy-owner check (kind 'check'). Each is a run row with no card, on a launcher
// instance of its own (cmd/ao gives it inst+"-chat"), so the engine and its janitor never see it; this package starts it, follows it, ends its row and removes its container.
package chat

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/agentfs"
	"agent_orchestrator/pkg/blockfix"
	"agent_orchestrator/pkg/boximages"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/hold"
	"agent_orchestrator/pkg/progress"
	"agent_orchestrator/pkg/store"
)

// Launcher is the part of the walled launcher a turn needs (*launcher.Walls has it).
type Launcher interface {
	Prepare(ctx context.Context, s contract.WakeSpec) (contract.WakeSpec, error)
	Start(ctx context.Context, s contract.WakeSpec) error
	Inspect(ctx context.Context, name string) (contract.ContainerState, error)
	Stop(ctx context.Context, name string, grace time.Duration) error // asks the container to end, and ends it after grace
	Remove(ctx context.Context, name string) error
	Inventory(ctx context.Context) ([]contract.ContainerInfo, error)
}

// The bounds of one podman call: the engine's (pkg/engine: a look 3 s, a transition 15 s, a readiness call 5 min). A podman that hangs never returns by itself, and a call that never
// returns keeps the chat's lock or the check's slot. The start has the long one: a chat run is not retried, so a slow start cut short is the turn lost.
var (
	inspectBound = 3 * time.Second
	removeBound  = 15 * time.Second
	startBound   = 5 * time.Minute
)

// leftover is what the last process left: its runs, and the time before which a container is its.
type leftover struct {
	before time.Time
	runs   []int64
}

// Runner starts and follows card-less runs. Ready, when set, proves a run ready before its container starts (the same readiness the engine asks).
type Runner struct {
	left     *leftover // what Sweep has not finished
	DB       *pgxpool.Pool
	Redact   store.Redactor      // may be nil: the broker, which takes the run's own secrets out of what the harness says it received
	Mask     func([]byte) []byte // masks secret shapes in an agent's text before it is quoted; nil: nothing is quoted
	L        Launcher
	Ready    func(ctx context.Context, sp contract.WakeSpec) error
	RunDir   string
	Instance string
	Poll     time.Duration // how often a running turn is inspected; zero: 2 s
	Unit     time.Duration // the length of a "minute" of the no-progress limit (pkg/progress); zero: a minute (tests use a second)
}

// starting holds the cancel of each start under way, which Stop ends. It is not a Runner field: a Runner is copied by value.
var starting sync.Map // startKey -> context.CancelFunc

type startKey struct {
	db  *pgxpool.Pool
	run int64
}

// Turn is one card-less run to start.
type Turn struct {
	Kind          string // chat or check
	RunKey        string // unique: a second Insert with the same key starts nothing
	Agent         string
	Project       int64  // the project whose environment the run uses (a check: its card's project); 0: the system project's (a chat). A check's run is of that project too, so what it is given (the broker's grant) is held to that project's secrets
	Mode          string // ro or rw
	ScratchVolume string // the podman volume that is the run's /state (the researcher's scratch, one per deputy-owner chat); "" the host workspace
	Workspace     string // stable key of the agent's workspace (its /state): chat-<id> keeps the session across turns
	ChatID        int64
	Message       string                // what the agent is told
	Attachments   []contract.Attachment // the pictures of a chat message, handed to the run when its model can see them
}

var unsafe = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// ContainerName is the container of a run key: the name is the lock.
func ContainerName(runKey string) string { return unsafe.ReplaceAllString(runKey, "-") }

// Insert writes the run row with its full provenance (the agent's current version, its provider, model and harness, the env version with a pinned digest) and returns its id. A key that
// exists already returns that run's id and false: nothing new is started. A missing piece is an error in words. link are the caller's writes that belong to the row (what points at it,
// what must hold before its first call): they commit with it or the row is not made, so no run is left that nobody follows. They are called only for a row this call made.
func (r *Runner) Insert(ctx context.Context, t Turn, link ...func(pgx.Tx, int64) error) (int64, bool, error) {
	var id int64
	if err := r.DB.QueryRow(ctx, `SELECT id FROM ao.runs WHERE run_key=$1`, t.RunKey).Scan(&id); err == nil {
		return id, false, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, err
	}
	var agentID, avID, provID int64
	var model, family, effort, harness string
	err := r.DB.QueryRow(ctx, `SELECT a.id, av.id, av.provider_id, av.model, coalesce(av.model_family,''), av.effort, av.harness_name FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id
		WHERE a.name=$1 AND a.archived_at IS NULL`, t.Agent).Scan(&agentID, &avID, &provID, &model, &family, &effort, &harness)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, fmt.Errorf("the agent %s does not exist or has no saved version", t.Agent)
	} else if err != nil {
		return 0, false, err
	}
	if model, err = store.RunModel(ctx, r.DB, provID, model, family); err != nil {
		return 0, false, err
	}
	envID, err := r.Env(ctx, t)
	if err != nil {
		return 0, false, err
	}
	evID, digest, hvID, err := r.pins(ctx, envID, harness)
	if err != nil {
		return 0, false, err
	}
	var chat any
	if t.ChatID != 0 {
		chat = t.ChatID
	}
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	// the goals a turn works for are pinned like a card run's (pkg/engine/run.go): its project's, else the system project's, the same rule as its environment (Env); goals cleared on the page pin nothing, so readiness refuses
	tag, err := tx.Exec(ctx, `INSERT INTO ao.runs(run_key, kind, chat_id, agent_id, phase, status, mode, agent_version_id, common_version_id, env_version_id, image_digest, harness_version_id,
			provider_id, model, effort, container_name, slot_pool, project_id, goals_version_id, attended, project_instr_ver_id)
		VALUES ($1,$2,$3,$4,'work','starting',$5,$6,(SELECT id FROM ao.instruction_versions WHERE project_id IS NULL ORDER BY version DESC LIMIT 1),$7,$8,$9,$10,$11,$12,$13,'chat',NULLIF($14::bigint,0),
			(SELECT g.id FROM ao.goals_versions g JOIN ao.projects p ON p.id=g.project_id WHERE p.id=coalesce(NULLIF($14::bigint,0),(SELECT id FROM ao.projects WHERE kind='system'))
				AND btrim(p.goals)<>'' ORDER BY g.version DESC LIMIT 1),
			-- attended: a chat turn a person typed (its chat has no schedule, is not the deputy-owner's own for a project and does not decide memory notes): the one fact that opens its egress and holds its writes (migration 0744)
			$2::text='chat' AND $3::bigint IS NOT NULL AND NOT EXISTS (SELECT 1 FROM ao.chats ch WHERE ch.id=$3::bigint AND (ch.schedule_id IS NOT NULL OR ch.runs_project_id IS NOT NULL OR ch.decides_notes)),
			-- a session about a project works by that project's instructions too
			CASE WHEN $2::text='chat' THEN (SELECT id FROM ao.instruction_versions WHERE project_id=NULLIF($14::bigint,0) ORDER BY version DESC LIMIT 1) END)
		ON CONFLICT (run_key) DO NOTHING`, t.RunKey, t.Kind, chat, agentID, t.Mode, avID, evID, digest, hvID, provID, model, effort, ContainerName(t.RunKey), t.Project)
	if err != nil {
		return 0, false, err
	}
	if err := tx.QueryRow(ctx, `SELECT id FROM ao.runs WHERE run_key=$1`, t.RunKey).Scan(&id); err != nil {
		return 0, false, err
	}
	fresh := tag.RowsAffected() == 1
	if fresh {
		for _, l := range link {
			if err := l(tx, id); err != nil {
				return 0, false, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	return id, fresh, nil
}

// pins is what a chat run is pinned to beside its agent: the environment's version with its image digest, and the harness. It refuses in words what a run cannot start without.
func (r *Runner) pins(ctx context.Context, envID int64, harness string) (evID int64, digest string, hvID int64, err error) {
	var dig *string
	var ref string
	if err := r.DB.QueryRow(ctx, `SELECT ev.id, ev.image_digest, ev.image_ref FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.id=$1`, envID).Scan(&evID, &dig, &ref); err != nil {
		return 0, "", 0, fmt.Errorf("the environment of this run has no saved version")
	}
	if dig == nil || *dig == "" {
		if boximages.Has(ref) {
			return 0, "", 0, fmt.Errorf("the image %s is not built on this machine; open the Health page and press Build under Box images, then send the message again", ref)
		}
		return 0, "", 0, fmt.Errorf("the environment's image has no recorded digest; a run refuses without one (ao admin env-image)")
	}
	var ok *time.Time
	if err := r.DB.QueryRow(ctx, `SELECT id, contract_ok_at FROM ao.harness_versions WHERE name=$1 AND is_current`, harness).Scan(&hvID, &ok); err != nil {
		return 0, "", 0, fmt.Errorf("the harness %s is not installed", harness)
	}
	if ok == nil {
		return 0, "", 0, fmt.Errorf("the harness %s has not passed the contract test; agents cannot use it yet", harness)
	}
	return evID, *dig, hvID, nil
}

// ChatMode is the one rule for the mode of a chat run: read-only when the system project's environment version holds a tool credential that is not marked in_ro (that secret is
// for rw runs only, and a chat has no card or reviewer between the owner's words and the agent's tools); otherwise rw, which the deputy's write-class tools (file_proposal,
// comment_on_card) need. A chat runs in that one environment (design fn-projenv 7), whichever agent it is with; a session about a project (project not 0) runs in the project's, where the
// secret files meant for rw runs only are left out (environment.Compose), so it is rw. The second value is the reason, in words.
func (r *Runner) ChatMode(ctx context.Context, project int64) (mode, why string, err error) {
	envID, err := r.Env(ctx, Turn{Kind: "chat", Project: project})
	if err != nil {
		return "", "", err
	}
	if project != 0 {
		return "rw", "read-write; secret files meant only for read-write runs are left out of a session about a project.", nil
	}
	var rwOnly bool
	if err := r.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM jsonb_array_elements(ev.secrets) s WHERE NOT coalesce((s->>'in_ro')::boolean, false))
		FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.id=$1`, envID).Scan(&rwOnly); err != nil {
		return "", "", fmt.Errorf("the environment of this chat has no saved version")
	}
	if rwOnly {
		return "ro", "read-only, because the environment holds a login that only read-write runs may have.", nil
	}
	return "rw", "read-write, because the environment holds no login that only read-write runs may have.", nil
}

// readOnlyAgent applies the agent's own rule over ChatMode's: an agent whose version is set to no tool servers (the researcher) only reads and answers, so its chat runs ro whatever the
// environment would give a chat, and the reason says so.
func (r *Runner) readOnlyAgent(ctx context.Context, agent, mode, why string) (string, string, error) {
	var noTools bool
	if err := r.DB.QueryRow(ctx, `SELECT av.no_tool_servers FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name=$1`, agent).Scan(&noTools); err != nil {
		return mode, why, fmt.Errorf("the agent %s cannot be read: %w", agent, err)
	}
	if noTools {
		return "ro", "read-only, because the agent is set to no tool servers.", nil
	}
	return mode, why, nil
}

// SystemProject is the one lookup of the system project (AO itself, kind system: migration 0700), whose environment is the workplace of every run with no card of its own.
func SystemProject(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (int64, error) {
	var id int64
	err := db.QueryRow(ctx, `SELECT id FROM ao.projects WHERE kind='system'`).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("this app has no system project (kind system), so a run with no card has no environment; the seed makes it (ao seed)")
	}
	return id, err
}

// Env is the environment a turn runs in: its project's (Turn.Project), else the system project's. There is no other source: an agent's default_env_id is not read (design fn-projenv 7).
func (r *Runner) Env(ctx context.Context, t Turn) (int64, error) {
	pid := t.Project
	if pid == 0 {
		var err error
		if pid, err = SystemProject(ctx, r.DB); err != nil {
			return 0, err
		}
	}
	var id int64
	var slug, kind string
	err := r.DB.QueryRow(ctx, `SELECT coalesce((SELECT e.id FROM ao.envs e WHERE e.project_id=p.id),0), p.slug, p.kind FROM ao.projects p WHERE p.id=$1 AND p.archived_at IS NULL`, pid).Scan(&id, &slug, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("the project of this run does not exist or is archived (an archived project starts no run)")
	} else if err != nil {
		return 0, fmt.Errorf("the project of this run cannot be read: %w", err)
	}
	if id == 0 {
		if kind == "system" {
			return 0, fmt.Errorf("the system project %s has no environment, so a chat has nowhere to run; give it one in Setup, Environments", slug)
		}
		return 0, fmt.Errorf("the project %s has no environment, so this run has nowhere to run; give it one on the project's Environment tab", slug)
	}
	return id, nil
}

// Outcome is how a turn ended: the run's status and, for a chat, the agent's answer.
type Outcome struct {
	Status, Reason, Reply string
}

// Run starts the inserted run and follows it to its end: prepare, readiness, start, inspect until it exits or the hung-run rule ends it (whether or not podman answers), then the row is
// ended and the container removed.
// The verb is deliver when the workspace holds a session (the launcher downgrades it to start when none is there). ctx is the app's life: when it ends (the app stops), at whatever
// step, the run is not ended here; it returns Outcome "running" and the next start's sweep and Recover end it. A stop is the app's, never the run's failure.
func (r *Runner) Run(ctx context.Context, runID int64, t Turn) Outcome {
	stopping := Outcome{Status: "running", Reason: "the app is stopping; the next start marks this run lost"}
	var harness, ref, digest string
	if err := r.DB.QueryRow(ctx, `SELECT h.path, ev.image_ref, r.image_digest FROM ao.runs r JOIN ao.harness_versions h ON h.id=r.harness_version_id
		JOIN ao.env_versions ev ON ev.id=r.env_version_id WHERE r.id=$1`, runID).Scan(&harness, &ref, &digest); err != nil {
		if ctx.Err() != nil {
			return stopping
		}
		return r.end(ctx, runID, "", "failed", "the run row cannot be read: "+err.Error(), nil)
	}
	name := ContainerName(t.RunKey)
	img, err := contract.PinnedImage(ref, digest)
	if err != nil {
		return r.end(ctx, runID, "", "failed", "the environment's image cannot be used: "+err.Error(), nil)
	}
	sp := contract.WakeSpec{RunKey: t.RunKey, Name: name, Image: img, Harness: harness, Verb: "deliver", Mode: t.Mode, CardUID: t.Workspace, Agent: t.Agent,
		Instance: r.Instance, Message: t.Message, Attachments: t.Attachments, ScratchVolume: t.ScratchVolume}
	sctx, cancel := context.WithTimeout(ctx, startBound) // prepare, readiness and start
	defer cancel()
	starting.Store(startKey{r.DB, runID}, cancel)
	defer starting.Delete(startKey{r.DB, runID})
	if r.stopped(ctx, runID) { // stopped between the row and here
		return r.end(ctx, runID, name, "cancelled", "", nil)
	}
	stopped, err := r.start(ctx, sctx, runID, sp)
	if stopped { // no container starts
		return r.end(ctx, runID, name, "cancelled", "", nil)
	}
	if err != nil {
		if ctx.Err() != nil {
			return stopping
		}
		why := err.Error()
		if errors.Is(sctx.Err(), context.DeadlineExceeded) {
			why = fmt.Sprintf("podman does not answer (the start did not end in %s: %s)", startBound, why)
		}
		return r.end(ctx, runID, name, "failed", "the run could not start: "+why, nil)
	}
	if r.stopped(ctx, runID) { // stopped while the container was starting: Stop may have found none to stop
		return r.end(ctx, runID, name, "cancelled", "", nil)
	}
	poll := r.Poll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	for {
		ictx, done := context.WithTimeout(ctx, inspectBound)
		st, err := r.L.Inspect(ictx, name)
		done()
		switch {
		case err == nil && st.Exists && st.Status == "exited":
			status, reason := r.exitWords(ctx, runID, st)
			o := r.end(ctx, runID, name, status, reason, &st)
			return o
		case err == nil && !st.Exists:
			return r.end(ctx, runID, name, "lost", "the container is gone", nil)
		default: // running, or podman does not say
			if r.stoppedFor(ctx, runID, removeBound) { // the graceful stop did not take: the container is removed
				return r.end(ctx, runID, name, "cancelled", "", nil)
			}
			clean := func(line string) (string, error) { return r.cleanQuote(ctx, runID, line) }
			if v, perr := progress.Check(ctx, r.DB, cmp.Or(r.Unit, time.Minute), runID, clean); perr == nil && v.Hung { // the one hung-run rule; an error means it could not tell, and the run goes on
				why := v.Words
				if err != nil {
					said, _ := Cut(Text(err.Error()), 160)
					why = "podman does not answer (" + said + "); " + why
				}
				return r.end(ctx, runID, name, "timeout", why, nil)
			}
		}
		select {
		case <-ctx.Done():
			return stopping
		case <-time.After(poll):
		}
	}
}

// start prepares the run and starts its container; stopped says that Stop took the run first.
func (r *Runner) start(ctx, sctx context.Context, runID int64, sp contract.WakeSpec) (stopped bool, err error) {
	if sp, err = r.L.Prepare(sctx, sp); err != nil {
		return false, err
	}
	if sp.Notice != "" { // one line for the run, however often it is prepared; run_id keeps it from being read as the owner's decision, no reply_to from being read as the answer
		if _, err := r.DB.Exec(sctx, `INSERT INTO ao.messages(chat_id, role, body, run_id, created_by) SELECT m.chat_id, 'system', $2::text, $1::bigint, ch.agent_id FROM ao.messages m JOIN ao.chats ch ON ch.id=m.chat_id
			WHERE m.run_id=$1 AND m.role='user' AND NOT EXISTS (SELECT 1 FROM ao.messages WHERE run_id=$1 AND role='system' AND body=$2)`, runID, sp.Notice); err != nil {
			log.Printf("chat: the notice of run %d was not stored: %v", runID, err)
		}
	}
	if r.Ready != nil {
		if err := r.Ready(sctx, sp); err != nil {
			return false, err
		}
	}
	tag, err := r.DB.Exec(ctx, `UPDATE ao.runs SET status='running', started_at=now() WHERE id=$1 AND status='starting'`, runID)
	if err != nil || tag.RowsAffected() == 0 {
		return err == nil, err
	}
	return false, r.L.Start(sctx, sp)
}

// exitWords is how a run whose container ended counts: ok for exit 0, else failed with the reason in words (a model the provider does not know is named).
func (r *Runner) exitWords(ctx context.Context, runID int64, st contract.ContainerState) (status, reason string) {
	if st.ExitCode == 0 {
		hold.Passed(ctx, r.DB, runID) // a turn the model answered ends a hold without a time
		return "ok", ""
	}
	if st.ExitCode == 12 {
		if words := r.holdWords(ctx, runID, st.Report); words != "" {
			return "failed", words
		}
	}
	var provider, model string
	if st.ExitCode == 13 && blockfix.SaidUnknownModel(st.Report) &&
		r.DB.QueryRow(ctx, `SELECT p.name, r.model FROM ao.runs r JOIN ao.providers p ON p.id=r.provider_id WHERE r.id=$1`, runID).Scan(&provider, &model) == nil {
		return "failed", blockfix.UnknownModel(provider, model)
	}
	return "failed", fmt.Sprintf("the harness exited with code %d", st.ExitCode)
}

// holdWords holds the provider of a turn that ended on its limit (pkg/hold), as a card's run does, and says so; "" when the report names no limit or it could not be kept.
func (r *Runner) holdWords(ctx context.Context, runID int64, report []byte) (words string) {
	l := hold.FromReport(report)
	if l == nil {
		return ""
	}
	err := pgx.BeginFunc(context.WithoutCancel(ctx), r.DB, func(tx pgx.Tx) error {
		var provider int64
		if err := tx.QueryRow(ctx, `SELECT provider_id FROM ao.runs WHERE id=$1`, runID).Scan(&provider); err != nil {
			return err
		}
		now := time.Now()
		s, err := hold.Set(ctx, tx, provider, *l, hold.Backoff(ctx, tx), now)
		words = s.Words(now)
		return err
	})
	if err != nil {
		return ""
	}
	return words
}

// end writes the run's end once (only a live row is ended), reads the answer from its outbox, and removes the container.
func (r *Runner) end(ctx context.Context, runID int64, name, status, reason string, st *contract.ContainerState) Outcome {
	o := Outcome{Status: status, Reason: reason}
	if name != "" {
		o.Reply = r.reply(name, st)
	}
	var exit any
	var res []byte
	if st != nil {
		exit, res = st.ExitCode, st.Result
	}
	var why any
	if status != "ok" {
		why = reason
	}
	tag, err := r.DB.Exec(context.WithoutCancel(ctx), `UPDATE ao.runs SET status=$2, reason=$3, exit_code=$4, result=coalesce($5::jsonb, result), ended_at=now() WHERE id=$1 AND status IN ('starting','running')`,
		runID, status, why, exit, res)
	if err == nil && tag.RowsAffected() == 0 { // the row was ended before (Stop): that end is the run's, whatever the container then did
		r.DB.QueryRow(context.WithoutCancel(ctx), `UPDATE ao.runs SET exit_code=coalesce($2, exit_code) WHERE id=$1 RETURNING status, coalesce(reason,'')`, runID, exit).Scan(&o.Status, &o.Reason)
	}
	if st != nil { // what the run did, as the harness's report says it: the same rule as a card run's (store.ReportStatsSet)
		if err := store.RecordReport(context.WithoutCancel(ctx), r.DB, runID, st.Report); err != nil {
			r.DB.Exec(context.WithoutCancel(ctx), `INSERT INTO ao.history(actor_id, kind, action, run_id, summary) VALUES ((SELECT id FROM ao.actors WHERE name='system'),'run','run.report_unrecorded',$1,$2)`,
				runID, "What the run did (turns, tokens) could not be recorded: "+err.Error())
		}
	}
	if st != nil { // the harness's half of what the run received, beside the launcher's (the engine records it the same way for a card run)
		if err := store.RecordHarnessReceived(context.WithoutCancel(ctx), r.DB, runID, st.Received, r.Redact); err != nil { // the run still ends; the failed write leaves a history row
			r.DB.Exec(context.WithoutCancel(ctx), `INSERT INTO ao.history(actor_id, kind, action, run_id, summary) VALUES ((SELECT id FROM ao.actors WHERE name='system'),'run','run.received_unrecorded',$1,$2)`,
				runID, "What the harness received could not be recorded: "+err.Error())
		}
	}
	if name != "" {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeBound)
		defer cancel()
		r.L.Remove(rctx, name)
	}
	return o
}

// stopGrace is how long a stopped run's harness gets to end by itself.
const stopGrace = 10 * time.Second

// cancelRow ends the run's row on a person's word, inside the caller's transaction, and says whether it was live. halt then ends what runs.
func cancelRow(ctx context.Context, tx pgx.Tx, runID int64, why string) (string, bool, error) {
	var name string
	err := tx.QueryRow(ctx, `UPDATE ao.runs SET status='cancelled', reason=$2, cancel_requested_at=now(), ended_at=now() WHERE id=$1 AND status IN ('starting','running') RETURNING container_name`,
		runID, why).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return name, err == nil, err
}

// halt ends the start of a cancelled run and stops its container, within removeBound.
func (r *Runner) halt(ctx context.Context, runID int64, name string) {
	if cancel, ok := starting.Load(startKey{r.DB, runID}); ok {
		cancel.(context.CancelFunc)()
	}
	sctx, done := context.WithTimeout(context.WithoutCancel(ctx), removeBound)
	defer done()
	if err := r.L.Stop(sctx, name, stopGrace); err != nil { // no container yet, or podman failed: Run sees the row and removes it
		log.Printf("chat: run R-%d was not stopped by its launcher: %v", runID, err)
	}
}

func (r *Runner) stopped(ctx context.Context, runID int64) bool { return r.stoppedFor(ctx, runID, 0) }

// stoppedFor says whether the run was cancelled at least age ago.
func (r *Runner) stoppedFor(ctx context.Context, runID int64, age time.Duration) bool {
	var ok bool
	r.DB.QueryRow(ctx, `SELECT status='cancelled' AND cancel_requested_at <= now() - make_interval(secs => $2) FROM ao.runs WHERE id=$1`, runID, age.Seconds()).Scan(&ok)
	return ok
}

// replyMax bounds an answer read from the outbox.
const replyMax = 256 << 10

// reply is the harness's final text: the newest /outbox/turn-*.txt, read through agentfs (the outbox is the agent's), else the summary of its result.json.
func (r *Runner) reply(name string, st *contract.ContainerState) string {
	dir := filepath.Join(r.RunDir, name, "outbox")
	var turns []string
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), "turn-") && strings.HasSuffix(e.Name(), ".txt") {
				turns = append(turns, e.Name())
			}
		}
	}
	sort.Strings(turns)
	if len(turns) > 0 {
		if tree, err := agentfs.Open(dir); err == nil {
			defer tree.Close()
			if b, err := tree.ReadFile(turns[len(turns)-1], replyMax); err == nil {
				return strings.TrimSpace(Text(string(b)))
			}
		}
	}
	if st != nil && st.Report != nil {
		var rep struct {
			Summary string `json:"summary"`
		}
		json.Unmarshal(st.Report, &rep)
		return strings.TrimSpace(Text(rep.Summary))
	}
	return ""
}

// Text is what an agent wrote as the database takes it: bytes that are not UTF-8 (a read cut inside a character, a binary page) become U+FFFD and NUL bytes are taken out. A line Postgres
// refuses is a line lost, so every agent text that becomes a line goes through this.
func Text(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}

// Cut is s cut to at most n bytes on a character boundary, and whether it was cut.
func Cut(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n], true
}

// Sweep clears what the last process left: its containers, and its chat and check runs, which end as lost. It is called before this process starts a turn. When podman does not answer,
// or does not remove a container, that run stays live (its container may be) and Sweep returns the error; a later call finishes the job and touches nothing this process made.
func (r *Runner) Sweep(ctx context.Context) (int, error) {
	again := r.left != nil
	if !again {
		rows, err := r.DB.Query(ctx, `SELECT id FROM ao.runs WHERE kind IN ('chat','check') AND status IN ('starting','running')`)
		if err != nil {
			return 0, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return 0, err
		}
		r.left = &leftover{before: time.Now().Truncate(time.Second), runs: ids}
	}
	inv, err := r.L.Inventory(ctx)
	if err != nil {
		return 0, err
	}
	var alive []string
	var failed error
	for _, c := range inv {
		if again && !c.Created.Before(r.left.before) { // made since: this process made it
			continue
		}
		if err := r.L.Remove(ctx, c.Name); err != nil {
			alive, failed = append(alive, c.Name), fmt.Errorf("the container %s was not removed: %w", c.Name, err)
		}
	}
	tag, err := r.DB.Exec(ctx, `UPDATE ao.runs SET status='lost', reason='the app restarted while this turn ran', ended_at=now() WHERE id = ANY($1) AND status IN ('starting','running')
		AND NOT (container_name = ANY($2))`, r.left.runs, append([]string{}, alive...))
	if err != nil {
		return len(inv), err
	}
	if failed == nil {
		r.left = nil
	}
	return int(tag.RowsAffected()), failed
}

// cleanQuote is store.CleanQuote for one of this runner's runs.
func (r *Runner) cleanQuote(ctx context.Context, run int64, text string) (string, error) {
	var key string
	if err := r.DB.QueryRow(ctx, `SELECT run_key FROM ao.runs WHERE id=$1`, run).Scan(&key); err != nil {
		return "", err
	}
	return store.CleanQuote(ctx, r.Redact, r.Mask, key, text)
}

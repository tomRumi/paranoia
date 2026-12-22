// Package chat runs the turns of an agent that are not card work: a chat turn (kind 'chat') and a deputy-owner check (kind 'check'). Each is a run row with no card, on a launcher
// instance of its own (cmd/ao gives it inst+"-chat"), so the engine and its janitor never see it; this package starts it, follows it, ends its row and removes its container.
package chat

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/agentfs"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/progress"
	"agent_orchestrator/pkg/store"
)

// Launcher is the part of the walled launcher a turn needs (*launcher.Walls has it).
type Launcher interface {
	Prepare(ctx context.Context, s contract.WakeSpec) (contract.WakeSpec, error)
	Start(ctx context.Context, s contract.WakeSpec) error
	Inspect(ctx context.Context, name string) (contract.ContainerState, error)
	Remove(ctx context.Context, name string) error
	Inventory(ctx context.Context) ([]contract.ContainerInfo, error)
}

// Runner starts and follows card-less runs. Ready, when set, proves a run ready before its container starts (the same readiness the engine asks).
type Runner struct {
	DB       *pgxpool.Pool
	Redact   store.Redactor // may be nil: the broker, which takes the run's own secrets out of what the harness says it received
	L        Launcher
	Ready    func(ctx context.Context, sp contract.WakeSpec) error
	RunDir   string
	Instance string
	Poll     time.Duration // how often a running turn is inspected; zero: 2 s
	Unit     time.Duration // the length of a "minute" of the no-progress limit (pkg/progress); zero: a minute (tests use a second)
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
// exists already returns that run's id and false: nothing new is started. A missing piece is an error in words.
func (r *Runner) Insert(ctx context.Context, t Turn) (int64, bool, error) {
	var id int64
	if err := r.DB.QueryRow(ctx, `SELECT id FROM ao.runs WHERE run_key=$1`, t.RunKey).Scan(&id); err == nil {
		return id, false, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, err
	}
	var agentID, avID, provID int64
	var model, effort, harness string
	err := r.DB.QueryRow(ctx, `SELECT a.id, av.id, av.provider_id, av.model, av.effort, av.harness_name FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id
		WHERE a.name=$1 AND a.archived_at IS NULL`, t.Agent).Scan(&agentID, &avID, &provID, &model, &effort, &harness)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, fmt.Errorf("the agent %s does not exist or has no saved version", t.Agent)
	} else if err != nil {
		return 0, false, err
	}
	envID, err := r.Env(ctx, t)
	if err != nil {
		return 0, false, err
	}
	var evID int64
	var digest *string
	if err := r.DB.QueryRow(ctx, `SELECT ev.id, ev.image_digest FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.id=$1`, envID).Scan(&evID, &digest); err != nil {
		return 0, false, fmt.Errorf("the environment of this run has no saved version")
	}
	if digest == nil || *digest == "" {
		return 0, false, fmt.Errorf("the environment's image has no recorded digest; a run refuses without one (ao admin env-image)")
	}
	var hvID int64
	var ok *time.Time
	if err := r.DB.QueryRow(ctx, `SELECT id, contract_ok_at FROM ao.harness_versions WHERE name=$1 AND is_current`, harness).Scan(&hvID, &ok); err != nil {
		return 0, false, fmt.Errorf("the harness %s is not installed", harness)
	}
	if ok == nil {
		return 0, false, fmt.Errorf("the harness %s has not passed the contract test; agents cannot use it yet", harness)
	}
	var chat any
	if t.ChatID != 0 {
		chat = t.ChatID
	}
	// the goals a turn works for are pinned like a card run's (pkg/engine/run.go): its project's, else the system project's, the same rule as its environment (Env); goals cleared on the page pin nothing, so readiness refuses
	tag, err := r.DB.Exec(ctx, `INSERT INTO ao.runs(run_key, kind, chat_id, agent_id, phase, status, mode, agent_version_id, common_version_id, env_version_id, image_digest, harness_version_id,
			provider_id, model, effort, container_name, slot_pool, project_id, goals_version_id, attended)
		VALUES ($1,$2,$3,$4,'work','starting',$5,$6,(SELECT id FROM ao.instruction_versions WHERE project_id IS NULL ORDER BY version DESC LIMIT 1),$7,$8,$9,$10,$11,$12,$13,'chat',NULLIF($14::bigint,0),
			(SELECT g.id FROM ao.goals_versions g JOIN ao.projects p ON p.id=g.project_id WHERE p.id=coalesce(NULLIF($14::bigint,0),(SELECT id FROM ao.projects WHERE kind='system'))
				AND btrim(p.goals)<>'' ORDER BY g.version DESC LIMIT 1),
			-- attended: a chat turn a person typed (its chat has no schedule): the one fact that opens its egress and holds its writes (migration 0744)
			$2::text='chat' AND $3::bigint IS NOT NULL AND NOT EXISTS (SELECT 1 FROM ao.chats ch WHERE ch.id=$3::bigint AND ch.schedule_id IS NOT NULL))
		ON CONFLICT (run_key) DO NOTHING`, t.RunKey, t.Kind, chat, agentID, t.Mode, avID, evID, *digest, hvID, provID, model, effort, ContainerName(t.RunKey), t.Project)
	if err != nil {
		return 0, false, err
	}
	if err := r.DB.QueryRow(ctx, `SELECT id FROM ao.runs WHERE run_key=$1`, t.RunKey).Scan(&id); err != nil {
		return 0, false, err
	}
	return id, tag.RowsAffected() == 1, nil
}

// ChatMode is the one rule for the mode of a chat run: read-only when the system project's environment version holds a tool credential that is not marked in_ro (that secret is
// for rw runs only, and a chat has no card or reviewer between the owner's words and the agent's tools); otherwise rw, which the deputy's write-class tools (file_proposal,
// comment_on_card) need. Every chat runs in that one environment (design fn-projenv 7), whichever agent it is with. The second value is the reason, in words.
func (r *Runner) ChatMode(ctx context.Context) (mode, why string, err error) {
	envID, err := r.Env(ctx, Turn{Kind: "chat"})
	if err != nil {
		return "", "", err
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

// Run starts the inserted run and follows it to its end: prepare, readiness, start, inspect until it exits or the no-progress rule ends it, then the row is ended and the container removed.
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
	sp, err = r.L.Prepare(ctx, sp)
	if err == nil && r.Ready != nil {
		err = r.Ready(ctx, sp)
	}
	if err == nil {
		if _, e := r.DB.Exec(ctx, `UPDATE ao.runs SET status='running', started_at=now() WHERE id=$1 AND status='starting'`, runID); e != nil {
			err = e
		}
	}
	if err == nil {
		err = r.L.Start(ctx, sp)
	}
	if err != nil {
		if ctx.Err() != nil {
			return stopping
		}
		return r.end(ctx, runID, name, "failed", "the run could not start: "+err.Error(), nil)
	}
	poll := r.Poll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	for {
		st, err := r.L.Inspect(ctx, name)
		switch {
		case err == nil && st.Exists && st.Status == "exited":
			status, reason := "ok", ""
			if st.ExitCode != 0 {
				status, reason = "failed", fmt.Sprintf("the harness exited with code %d", st.ExitCode)
			}
			o := r.end(ctx, runID, name, status, reason, &st)
			return o
		case err == nil && !st.Exists:
			return r.end(ctx, runID, name, "lost", "the container is gone", nil)
		case err == nil && st.Exists:
			if v, perr := progress.Check(ctx, r.DB, cmp.Or(r.Unit, time.Minute), runID); perr == nil && v.Hung { // the one hung-run rule; an error means it could not tell, and the run goes on
				return r.end(ctx, runID, name, "timeout", v.Words, nil)
			}
		}
		select {
		case <-ctx.Done():
			return stopping
		case <-time.After(poll):
		}
	}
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
	r.DB.Exec(context.WithoutCancel(ctx), `UPDATE ao.runs SET status=$2, reason=$3, exit_code=$4, result=coalesce($5::jsonb, result), ended_at=now() WHERE id=$1 AND status IN ('starting','running')`,
		runID, status, why, exit, res)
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
		r.L.Remove(context.WithoutCancel(ctx), name)
	}
	return o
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

// Sweep is the chat instance's own clean-up at start: every container of the instance is removed (a turn in flight did not survive the restart), and every live chat or check run is
// marked lost in words. Networks are the launcher's (SweepNetworks), called by the wiring.
func (r *Runner) Sweep(ctx context.Context) (int, error) {
	inv, err := r.L.Inventory(ctx)
	if err != nil {
		return 0, err
	}
	for _, c := range inv {
		r.L.Remove(ctx, c.Name)
	}
	tag, err := r.DB.Exec(ctx, `UPDATE ao.runs SET status='lost', reason='the app restarted while this turn ran', ended_at=now() WHERE kind IN ('chat','check') AND status IN ('starting','running')`)
	if err != nil {
		return len(inv), err
	}
	return int(tag.RowsAffected()), nil
}

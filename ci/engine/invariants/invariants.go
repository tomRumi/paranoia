// Package invariants states what must be true of the database at every committed moment, as code, one function per invariant, reading only the database.
// Any test can call All against a transaction; the chaos checker calls Check from outside the engine's process. Every invariant names its source in the design or
// the owner's words, and ci/engine/invariants/invariants_test.go proves that each one can fail: it corrupts a row and requires this invariant to report it.
package invariants

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/evidence"
)

// Violation is one broken invariant on one card (or on the whole database when Card is empty).
type Violation struct {
	Invariant string
	Card      string
	Detail    string
}

func (v Violation) String() string {
	if v.Card == "" {
		return fmt.Sprintf("[%s] %s", v.Invariant, v.Detail)
	}
	return fmt.Sprintf("[%s] %s: %s", v.Invariant, v.Card, v.Detail)
}

// Invariant is one named statement and the function that checks it.
type Invariant struct {
	Name      string
	Statement string
	Source    string
	Check     func(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error)
}

// MaxAttempts is the engine's attempt cap (design 4.1, G1): a number the design states, not one read from the engine.
const MaxAttempts = 3

// All lists the invariants in a fixed order.
var All = []Invariant{
	{"one-position", "A card is in exactly one place: Backlog, at one node of its pinned graph, Blocked or Done, and its columns agree with that place. A Done card has no open Decision, and has acceptance criteria that have all passed.",
		"backlog 'Engine gate' 1 (a card in exactly one state); design 4.1 (a card's position is its row)", onePosition},
	{"gate-needs-approval", "No card is past a gate of the stage it works in without a recorded approval in its current placement (and none is in Done without every gate of the stage before Done). Excepted: the gates of a stage a hand move jumped over in this placement, until the card enters that stage at its start.",
		"backlog 'Engine gate' 1; design 4.4 steps 4-6; owner words via slices/1-state.md fix item 4", gateNeedsApproval},
	{"gate-decisions-allowed", "Every gate Decision there is, wherever its card is now and in whatever placement it was made, has an allowed decider: the owner role for an owner gate (an owner may also answer an agent gate that escalated), the engine for a gate that asks for nothing and for an agent gate on its reviewer's recorded verdict of that placement.",
		"design 4.4 steps 3-6, 12 (only the owner role passes an owner gate); verification of the engine gate, finding 1: the first check looked at the gates of the card's current stage only, and an engine that approved an owner gate by itself went unseen", gateDecisionsAllowed},
	{"approval-has-evidence", "An approval the engine made on a reviewer's verdict names the reviewer's run, and that run's session (the same agent's runs on the card in that placement) holds what the gate asks of the reviewer itself (the entries of kind reviewer_check): an allowed read of the target, or a command Paranoia ran for the session that ended with exit code 0 (never a log line or an attached file).",
		"design 4.4 'Real-review rule'; fresh-eyes attack 1 of the engine gate", approvalHasEvidence},
	{"inbox-iff-gate-waits", "An approval item is open exactly while its card waits at that owner gate; a failure item or an engine question is open only while the card is blocked; a Decision item only while its Decision waits, and every waiting Decision on a card has one; an agent's question is open only while its card runs or waits for the answer, and a card that waits for the answer has one.",
		"backlog 'Engine gate' 1; design 4.4 step 5, 4.9, 5.5; slices/1-state.md fix list 2; migration 0008", inboxIffGateWaits},
	{"run-has-position", "A live run belongs to a card whose position allows it: at that agent node (or agent gate), starting or running. A starting or running card has exactly its live run. On a Checks step the live runs are its checks', one each, and a running card there may have none (a check waits for an answer or a start).",
		"backlog 'Engine gate' 1 (no run without a card position that allows it); design 4.3", runHasPosition},
	{"one-running-step", "At most one live (starting or running) run per card, but for the checks of the Checks step a card is at: one each.", "backlog 'Engine gate' 1 (one running step per card)", oneRunningStep},
	{"history-records-moves", "Every placement, every applied command, every gate outcome and every arrival in Done has its history row; a card has at most one re-run row per changed image.",
		"backlog 'Engine gate' 1 (history records every move); design 4.9 (history on every command)", historyRecordsMoves},
	{"only-permitted-moves", "Every recorded hand move is in the role's moves table, Blocked is left only to the stage it came from or Backlog, and no move forward leaves a stage whose exit gates had no approval (nor reaches Done past an unapproved gate).",
		"backlog 'Engine gate' 1 (only permitted moves succeed); design 4.4 role-move matrix, 4.9; owner words in slices/1-state.md (Blocked returns only to its stage)", onlyPermittedMoves},
	{"attempts-and-lease", "Attempts stay between 0 and the cap; a lease implies a counted attempt; a card at rest (Backlog, Done) holds neither; round counters are never negative.",
		"design 4.1 G1 (counter committed before the work, cap 3), 4.4 step 7 (rounds)", attemptsAndLease},
	{"slots-match-runs", "A slot is held exactly by a live run; the live runs of the project and of the box never exceed their limits.",
		"design 4.7 (a slot is a live runs row, held only while a container exists; limits read at each try)", slotsMatchRuns},
	{"wip-holders", "WIP is held only by cards in a WIP stage (or about to release it), never more than the project's limit; a card that waits for a person holds none, and a card worked on inside a WIP stage past the stage node holds one.",
		"design 4.7 (WIP; PAR-320: a card that waits for a person is set aside; released leaving the group)", wipHolders},
	{"run-numbering", "Runs of one position are numbered 1..n without gaps or repeats; a run's key and attempt agree; runs, decisions and commands never name a placement the card has not had.",
		"design 4.5, 4.6 (keys from coordinates), 4.9 (placement)", runNumbering},
	{"runs-tidy", "A finished run has an end time and no slot, a live run has no end time, a running run has a start time.", "design 4.5 (collect writes outcome and releases the slot in one transaction)", runsTidy},
	{"effects-sane", "A done restore point is verified; a done publish has an end; an effect belongs to a card; a publish has a fresh restore point before it and a second publish key only after the owner chose publish again; every publish without another round has its decided Decision.", "design 4.6 (effects table; restore point verified before it counts)", effectsSane},
	{"decisions-sane", "A decided or rejected Decision names who decided it and when; a waiting one names nobody; a waiting engine Decision belongs to a blocked card.",
		"design 4.4 ('every gate outcome is a Decision row'), 4.9 (engine Decisions in the MVP)", decisionsSane},
	{"run-env-is-the-projects", "A card's run ran on a version of its own project's env, or of a retired env (a run from before the project owned one); never on another project's env or the template.",
		"design fn-projenv 4 (startRun resolves the project's env; a running card keeps its run's version)", runEnvIsTheProjects},
	{"places-wait-one-way", "A card that waits for another one that changes the same place was not let through and has not written in its placement (only such a card is waited for), and no two waiting cards name each other.",
		"PAR-298, PAR-317 (owner words: parked and not block the workflow; two cards never wait for each other)", placesWaitOneWay},
}

// Check runs every invariant in one read-only transaction (a single snapshot, so a running engine cannot show the checker half of a transition).
func Check(ctx context.Context, db interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}, gs *Graphs) ([]Violation, error) {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	return CheckTx(ctx, tx, gs)
}

// CheckTx runs every invariant inside tx.
func CheckTx(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	var out []Violation
	for _, inv := range All {
		v, err := inv.Check(ctx, tx, gs)
		if err != nil {
			return out, fmt.Errorf("%s: %w", inv.Name, err)
		}
		out = append(out, v...)
	}
	return out, nil
}

// Names of the invariants that reported.
func Names(vs []Violation) []string {
	m := map[string]bool{}
	for _, v := range vs {
		m[v.Invariant] = true
	}
	var o []string
	for k := range m {
		o = append(o, k)
	}
	sort.Strings(o)
	return o
}

// ---- helpers -----------------------------------------------------------------------------------------------

type cardRow struct {
	ID, Project, WFV       int64
	Key, UID               string
	Stage, State, Detail   string
	Node                   string
	Placement, Attempts    int
	Lease                  bool
	WipHeld                bool
	WipBack                bool // gave its place back to wait for a person, and goes first for the next (PAR-320)
	PlacesWait             bool // waits for another card that changes the same place (PAR-298)
	Tag, BlockedFrom       string
	DoneAt                 bool
	Rounds                 map[string]int
	RoundsMax, WipLimit    int
	OpenDecisions          int // Decisions linked to the card that still wait for a person (any kind)
	CriteriaOpen, Criteria int // acceptance criteria of the card not passed, and all of them
}

func loadCards(ctx context.Context, tx pgx.Tx) ([]cardRow, error) {
	rows, err := tx.Query(ctx, `SELECT c.id, c.project_id, coalesce(c.workflow_version_id,0), p.prefix||'-'||c.no, c.uid::text, c.stage_key, c.state, c.state_detail, coalesce(c.engine_node,''),
		c.placement_seq, c.attempts, c.claimed_until IS NOT NULL, c.wip_held, coalesce(c.blocked_tag,''), coalesce(c.blocked_from_stage,''), c.done_at IS NOT NULL, c.rounds::text, coalesce(p.review_rounds,0), p.wip_limit,
		(SELECT count(*) FROM ao.decisions d WHERE d.card_id=c.id AND d.status='waiting'),
		(SELECT count(*) FROM ao.card_criteria k WHERE k.card=c.id AND k.passed IS NOT TRUE), (SELECT count(*) FROM ao.card_criteria k WHERE k.card=c.id),
		c.state='ready' AND coalesce(c.places ? 'waiting' AND (c.places->>'placement')::int = c.placement_seq, false), c.wip_back
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id ORDER BY c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cardRow
	for rows.Next() {
		var c cardRow
		var rj string
		if err := rows.Scan(&c.ID, &c.Project, &c.WFV, &c.Key, &c.UID, &c.Stage, &c.State, &c.Detail, &c.Node, &c.Placement, &c.Attempts, &c.Lease, &c.WipHeld, &c.Tag, &c.BlockedFrom, &c.DoneAt, &rj, &c.RoundsMax, &c.WipLimit, &c.OpenDecisions, &c.CriteriaOpen, &c.Criteria, &c.PlacesWait, &c.WipBack); err != nil {
			return nil, err
		}
		c.Rounds = parseRounds(rj)
		out = append(out, c)
	}
	return out, rows.Err()
}

func parseRounds(s string) map[string]int {
	m := map[string]int{}
	s = strings.Trim(strings.TrimSpace(s), "{}")
	if s == "" {
		return m
	}
	for _, kv := range strings.Split(s, ",") {
		p := strings.SplitN(kv, ":", 2)
		if len(p) != 2 {
			continue
		}
		var n int
		fmt.Sscanf(strings.TrimSpace(p[1]), "%d", &n)
		m[strings.Trim(strings.TrimSpace(p[0]), `"`)] = n
	}
	return m
}

func (c cardRow) v(inv, f string, a ...any) Violation {
	return Violation{Invariant: inv, Card: c.Key, Detail: fmt.Sprintf(f, a...)}
}

func graphOf(ctx context.Context, tx pgx.Tx, gs *Graphs, c cardRow) (*G, bool, error) {
	if c.WFV == 0 {
		return nil, false, nil
	}
	g, err := gs.get(ctx, tx, c.WFV)
	if err != nil {
		return nil, false, err
	}
	return g, true, nil
}

// ---- 1 ------------------------------------------------------------------------------------------------------

// statesAt: which states a card may have at a node of this type.
func statesAt(n gnode) map[string]bool {
	switch n.Type {
	case "stage":
		if n.Cfg.Kind == "done" { // waiting_gate: the owner's wait for the grades in front of Done (pkg/engine holdForGrades)
			return map[string]bool{"ready": true, "waiting_gate": true, "done": true, "blocked": true}
		}
		return map[string]bool{"ready": true, "waiting_wip": true, "blocked": true}
	case "agent":
		return map[string]bool{"ready": true, "starting": true, "running": true, "waiting_slot": true, "waiting_infra": true, "waiting_provider": true, "waiting_wip": true, "waiting_research": true, "waiting_owner": true, "blocked": true}
	case "gate":
		if n.Cfg.Gate == "agent" { // an agent gate whose approver escalates becomes an owner gate (design 4.4 step 4): it may wait for the owner
			return map[string]bool{"ready": true, "starting": true, "running": true, "waiting_gate": true, "waiting_slot": true, "waiting_infra": true, "waiting_provider": true, "waiting_wip": true, "waiting_research": true, "waiting_owner": true, "blocked": true}
		}
		return map[string]bool{"ready": true, "waiting_gate": true, "waiting_wip": true, "blocked": true}
	case "checks":
		return map[string]bool{"ready": true, "starting": true, "running": true, "waiting_gate": true, "waiting_slot": true, "waiting_infra": true, "waiting_provider": true, "waiting_wip": true, "waiting_research": true, "waiting_owner": true, "blocked": true}
	case "condition", "connector": // in a stage with a limit they take the place back before they work
		return map[string]bool{"ready": true, "waiting_wip": true, "blocked": true}
	}
	return map[string]bool{"ready": true, "blocked": true}
}

func onePosition(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	cards, err := loadCards(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []Violation
	for _, c := range cards {
		g, ok, err := graphOf(ctx, tx, gs, c)
		if err != nil {
			return nil, err
		}
		if c.State == "idle" {
			if c.Node != "" || c.WipHeld || c.DoneAt {
				out = append(out, c.v("one-position", "idle card has node %q, wip_held=%v, done=%v", c.Node, c.WipHeld, c.DoneAt))
			}
			if ok && c.Stage != g.Backlog {
				out = append(out, c.v("one-position", "idle card sits in stage %q, not in Backlog (%q)", c.Stage, g.Backlog))
			}
			if !ok && c.Stage != "backlog" {
				out = append(out, c.v("one-position", "never-placed card sits in stage %q", c.Stage))
			}
			continue
		}
		if !ok {
			out = append(out, c.v("one-position", "state %s with no pinned workflow version", c.State))
			continue
		}
		n, has := g.nodes[c.Node]
		if !has {
			out = append(out, c.v("one-position", "state %s at node %q, which the pinned graph does not have", c.State, c.Node))
			continue
		}
		if !statesAt(n)[c.State] {
			out = append(out, c.v("one-position", "state %s at %s node %s (%s) is not a state a card can have there", c.State, n.Type, n.ID, n.Cfg.Name))
		}
		if st := g.stageOf[c.Node]; st != "" && c.Stage != st {
			out = append(out, c.v("one-position", "node %s belongs to stage %q but the card says stage %q", c.Node, st, c.Stage))
		}
		if c.State == "done" {
			if n.Type != "stage" || n.Cfg.Kind != "done" || !c.DoneAt || c.WipHeld {
				out = append(out, c.v("one-position", "done card: node %s (%s), done_at=%v, wip_held=%v", n.ID, n.Type, c.DoneAt, c.WipHeld))
			}
			if c.OpenDecisions > 0 { // drift row 24: a card is Done only when no Decision linked to it is open (pkg/engine/transition.go, stageTick)
				out = append(out, c.v("one-position", "done card with %d open Decision(s)", c.OpenDecisions))
			}
			if c.Criteria == 0 || c.CriteriaOpen > 0 { // a card is Done only when it has criteria and every one has passed (pkg/engine/transition.go, stageTick)
				out = append(out, c.v("one-position", "done card with %d criteria, %d not passed", c.Criteria, c.CriteriaOpen))
			}
		} else if c.DoneAt && !(n.Type == "stage" && n.Cfg.Kind == "done") {
			out = append(out, c.v("one-position", "card has done_at but is %s at %s", c.State, n.ID))
		}
		if c.State == "blocked" {
			if c.Tag == "" || c.BlockedFrom == "" || c.BlockedFrom != c.Stage {
				out = append(out, c.v("one-position", "blocked card: tag=%q blocked_from=%q stage=%q", c.Tag, c.BlockedFrom, c.Stage))
			}
		}
		if (c.State == "blocked" || strings.HasPrefix(c.State, "waiting_")) && strings.TrimSpace(c.Detail) == "" {
			out = append(out, c.v("one-position", "%s card says nothing about why (state_detail empty)", c.State))
		}
	}
	return out, nil
}

// ---- 2 ------------------------------------------------------------------------------------------------------

func gateNeedsApproval(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	cards, err := loadCards(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []Violation
	for _, c := range cards {
		g, ok, err := graphOf(ctx, tx, gs, c)
		if err != nil {
			return nil, err
		}
		if !ok || c.State == "idle" {
			continue
		}
		if _, has := g.nodes[c.Node]; !has {
			continue
		}
		// A parent that waited for its subtasks (design 4.7: stage waits_children) goes to Done when the last one is Done, without passing Build, QA and Publish itself: its subtasks did, each
		// through every gate (this invariant holds for them as for any card). Only a card that really waited (the history row of the engine) and whose subtasks are ALL Done is excused.
		if c.State == "done" {
			var waited, open int
			if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='card.waits_children'), (SELECT count(*) FROM ao.cards k JOIN ao.cards f ON f.id=k.parent_card_id WHERE f.id=$1 AND k.state<>'done' AND k.backlog_list<>'closed'
				AND NOT EXISTS (SELECT 1 FROM ao.history h WHERE h.card_id=k.id AND h.action='card.reopened' AND h.at>f.done_at))`, c.ID).Scan(&waited, &open); err != nil {
				return nil, err
			}
			if waited > 0 && open == 0 {
				continue
			}
		}
		// The gates a card must have passed are those of the stage it works in and stands behind (a hand move leaves a stage with its exit gates passed, and Backlog has none,
		// so a card may enter a stage in the middle of the flow), and, in Done, every gate of the stage that leads into Done: no way to Done without them.
		gates, err := g.gatesFor(ctx, tx, c.ID)
		if err != nil {
			return nil, err
		}
		behind := g.before(c.Node)
		here := g.stageOf[c.Node]
		if g.isDoneStage(here) {
			here = g.lastWorkStage()
			behind = map[string]bool{}
			for _, gt := range gates {
				behind[gt.ID] = true
			}
		}
		for _, gt := range gates {
			if !behind[gt.ID] || g.stageOf[gt.ID] != here {
				continue
			}
			var n int
			err := tx.QueryRow(ctx, `SELECT count(*) FROM ao.decisions d WHERE d.card_id=$1 AND d.kind='gate' AND d.gate_node_id=$2::text AND d.placement=($3::text)::int AND d.chosen='approve' AND d.status='decided'`,
				c.ID, gt.ID, fmt.Sprint(c.Placement)).Scan(&n)
			if err != nil {
				return nil, err
			}
			if n == 0 {
				jumped, err := jumpedOver(ctx, tx, g, c.ID, here)
				if err != nil {
					return nil, err
				}
				if jumped {
					continue
				}
				out = append(out, c.v("gate-needs-approval", "is %s at %s, past the %s gate %s (%s) of placement %d, which has no approval on record", c.State, c.Node, gt.Cfg.Gate, gt.ID, gt.Cfg.Name, c.Placement))
			}
		}
	}
	return out, nil
}

// jumpedOver: whether, in the card's current placement, a hand move went past the whole of this stage and the card has not entered it at its start since. Such a card can be sent
// back into the middle of the stage (a bug from QA goes to Implement) and never met the gates before that point: whoever placed it there chose so (PAR-81). It rests on the move
// itself: a card with no run of a step proves nothing, an engine that skipped the step leaves none either.
func jumpedOver(ctx context.Context, tx pgx.Tx, g *G, card int64, stage string) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT action, coalesce(before->>'gate_from',''), coalesce(after->>'stage',''), coalesce(summary,'') FROM ao.history
		WHERE card_id=$1 AND action IN ('card.placed','card.moved','card.enter') AND id >= (SELECT max(id) FROM ao.history WHERE card_id=$1 AND action='card.placed') ORDER BY id`, card)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	node, _ := g.stageNode(stage)
	past := func(to string) bool { return to != g.Blocked && !g.isDoneStage(to) && g.idx[to] > g.idx[stage] }
	jumped := false
	for rows.Next() {
		var action, from, to, summary string
		if err := rows.Scan(&action, &from, &to, &summary); err != nil {
			return false, err
		}
		switch action {
		case "card.placed":
			jumped = past(to)
		case "card.moved":
			if to == stage {
				jumped = false
			} else if g.idx[from] < g.idx[stage] && past(to) {
				jumped = true
			}
		case "card.enter":
			if summary == "entered "+node.Cfg.Name {
				jumped = false
			}
		}
	}
	return jumped, rows.Err()
}

// ---- 3 ------------------------------------------------------------------------------------------------------

func inboxIffGateWaits(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	var out []Violation
	rows, err := tx.Query(ctx, `SELECT p.prefix||'-'||c.no, coalesce(c.engine_node,''),
		(SELECT count(*) FROM ao.inbox_items i WHERE i.card_id=c.id AND i.kind='approval' AND i.status='open' AND i.gate_node_id IS NOT DISTINCT FROM c.engine_node)
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.state='waiting_gate'`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key, node string
		var n int
		rows.Scan(&key, &node, &n)
		if n != 1 {
			out = append(out, Violation{"inbox-iff-gate-waits", key, fmt.Sprintf("waits at gate %s with %d open approval items (exactly one is required)", node, n)})
		}
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT i.id, p.prefix||'-'||c.no, i.kind, c.state, coalesce(c.engine_node,''), coalesce(i.gate_node_id,'')
		FROM ao.inbox_items i JOIN ao.cards c ON c.id=i.card_id JOIN ao.projects p ON p.id=c.project_id WHERE i.status='open'
		 AND ((i.kind='approval' AND NOT (c.state='waiting_gate' AND c.engine_node IS NOT DISTINCT FROM i.gate_node_id))
		   OR (i.kind='failure' AND c.state<>'blocked')
		   OR (i.kind='decision' AND c.state<>'blocked' AND EXISTS (SELECT 1 FROM ao.decisions d WHERE d.id=i.decision_id AND d.kind='engine'))
		   OR (i.kind='decision' AND NOT EXISTS (SELECT 1 FROM ao.decisions d WHERE d.id=i.decision_id AND d.status='waiting'))
		   OR (i.kind='question' AND c.state NOT IN ('starting','running','waiting_owner','waiting_wip')))`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var key, kind, st, node, gn string
		rows.Scan(&id, &key, &kind, &st, &node, &gn)
		out = append(out, Violation{"inbox-iff-gate-waits", key, fmt.Sprintf("open %s item %d (gate %q) while the card is %s at %q", kind, id, gn, st, node)})
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.state='waiting_owner'
		AND NOT EXISTS (SELECT 1 FROM ao.inbox_items i WHERE i.card_id=c.id AND i.kind='question' AND i.status='open')`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key string
		rows.Scan(&key)
		out = append(out, Violation{"inbox-iff-gate-waits", key, "waits for the owner's answer and no question is open for it"})
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT p.prefix||'-'||c.no, d.id, (SELECT count(*) FROM ao.inbox_items i WHERE i.decision_id=d.id AND i.status='open' AND i.kind='decision')
		FROM ao.decisions d JOIN ao.cards c ON c.id=d.card_id JOIN ao.projects p ON p.id=c.project_id WHERE d.kind IN ('engine','choice') AND d.status='waiting'`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key string
		var id int64
		var n int
		rows.Scan(&key, &id, &n)
		if n != 1 {
			out = append(out, Violation{"inbox-iff-gate-waits", key, fmt.Sprintf("waiting Decision D-%d has %d open questions (exactly one is required: an engine's or an agent's Decision is answered there)", id, n)})
		}
	}
	rows.Close()
	return out, rows.Err()
}

// ---- 4, 5 ---------------------------------------------------------------------------------------------------

func runHasPosition(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	cards, err := loadCards(ctx, tx)
	if err != nil {
		return nil, err
	}
	byID := map[int64]cardRow{}
	for _, c := range cards {
		byID[c.ID] = c
	}
	type live struct {
		ID, Card       int64
		Node, Kind     string
		Status, RunKey string
	}
	rows, err := tx.Query(ctx, `SELECT id, card_id, coalesce(node_id,''), kind, status, run_key FROM ao.runs WHERE status IN ('starting','running') AND card_id IS NOT NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var lives []live
	for rows.Next() {
		var l live
		rows.Scan(&l.ID, &l.Card, &l.Node, &l.Kind, &l.Status, &l.RunKey)
		lives = append(lives, l)
	}
	rows.Close()
	perCard := map[int64][]live{}
	var out []Violation
	for _, l := range lives {
		c := byID[l.Card]
		perCard[l.Card] = append(perCard[l.Card], l)
		g, ok, err := graphOf(ctx, tx, gs, c)
		if err != nil {
			return nil, err
		}
		if !ok {
			out = append(out, c.v("run-has-position", "live run R-%d on a card with no pinned graph", l.ID))
			continue
		}
		n := g.nodes[c.Node]
		switch {
		case n.Type == "checks":
			switch {
			case !g.checkOf(c.Node, l.Node) || l.Kind != "step":
				out = append(out, c.v("run-has-position", "live run R-%d (%s of node %s) is no check of the step %s", l.ID, l.Kind, l.Node, c.Node))
			case l.Status == "running" && c.State != "running", l.Status == "starting" && c.State != "starting" && c.State != "running":
				out = append(out, c.v("run-has-position", "run R-%d is %s but the card is %s", l.ID, l.Status, c.State))
			}
		case l.Node != c.Node:
			out = append(out, c.v("run-has-position", "live run R-%d is for node %s, the card is at %q", l.ID, l.Node, c.Node))
		case n.Type != "agent" && !(n.Type == "gate" && n.Cfg.Gate == "agent"):
			out = append(out, c.v("run-has-position", "live run R-%d at %s node %s: nothing runs there", l.ID, n.Type, n.ID))
		case (n.Type == "agent") != (l.Kind == "step"):
			out = append(out, c.v("run-has-position", "live run R-%d has kind %s at a %s node", l.ID, l.Kind, n.Type))
		case l.Status == "running" && c.State != "running":
			out = append(out, c.v("run-has-position", "run R-%d is running but the card is %s", l.ID, c.State))
		case l.Status == "starting" && c.State != "starting":
			out = append(out, c.v("run-has-position", "run R-%d is starting but the card is %s (expected starting)", l.ID, c.State))
		}
		if !strings.HasPrefix(l.RunKey, fmt.Sprintf("card:%s:p%d:", c.UID, c.Placement)) {
			out = append(out, c.v("run-has-position", "live run R-%d (%s) is not of the card's current placement %d", l.ID, l.RunKey, c.Placement))
		}
	}
	for _, c := range cards {
		onChecks := false
		if g, ok, err := graphOf(ctx, tx, gs, c); err != nil {
			return nil, err
		} else if ok {
			onChecks = g.nodes[c.Node].Type == "checks"
		}
		if onChecks && c.State == "starting" && !slices.ContainsFunc(perCard[c.ID], func(l live) bool { return l.Status == "starting" }) {
			out = append(out, c.v("run-has-position", "card is starting with no starting run"))
		}
		if !onChecks && (c.State == "running" || c.State == "starting") {
			n := 0
			for _, l := range perCard[c.ID] {
				if l.Status == c.State {
					n++
				}
			}
			if n != 1 {
				out = append(out, c.v("run-has-position", "card is %s with %d %s runs (exactly one is required)", c.State, n, c.State))
			}
		}
	}
	return out, nil
}

func oneRunningStep(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	rows, err := tx.Query(ctx, `SELECT p.prefix||'-'||c.no, count(*) FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id JOIN ao.projects p ON p.id=c.project_id
		LEFT JOIN ao.workflow_versions v ON v.id=c.workflow_version_id
		WHERE r.status IN ('starting','running') GROUP BY 1, c.engine_node, v.graph HAVING count(*) > 1 AND NOT (count(*) = count(DISTINCT r.node_id)
			AND coalesce(v.graph->'nodes' @> jsonb_build_array(jsonb_build_object('id', c.engine_node, 'type', 'checks')), false))`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Violation
	for rows.Next() {
		var key string
		var n int
		rows.Scan(&key, &n)
		out = append(out, Violation{"one-running-step", key, fmt.Sprintf("%d live runs at once", n)})
	}
	return out, rows.Err()
}

// ---- 6 ------------------------------------------------------------------------------------------------------

func historyRecordsMoves(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	var out []Violation
	add := func(sql string, f string) error {
		rows, err := tx.Query(ctx, sql)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key, d string
			if err := rows.Scan(&key, &d); err != nil {
				return err
			}
			out = append(out, Violation{"history-records-moves", key, fmt.Sprintf(f, d)})
		}
		return rows.Err()
	}
	if err := add(`SELECT p.prefix||'-'||c.no, c.placement_seq||' placements, '||(SELECT count(*) FROM ao.history h WHERE h.card_id=c.id AND h.action='card.placed')||' placed rows'
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.placement_seq <> (SELECT count(*) FROM ao.history h WHERE h.card_id=c.id AND h.action='card.placed')`,
		"placement counter and history disagree: %s"); err != nil {
		return nil, err
	}
	if err := add(`SELECT p.prefix||'-'||c.no, m.kind||' command '||m.id FROM ao.commands m JOIN ao.cards c ON c.id=m.card_id JOIN ao.projects p ON p.id=c.project_id
		WHERE m.status='applied' AND NOT EXISTS (SELECT 1 FROM ao.history h WHERE h.card_id=m.card_id AND h.after->>'cmd' = m.id)`,
		"applied %s has no history row"); err != nil {
		return nil, err
	}
	if err := add(`SELECT p.prefix||'-'||c.no, 'move command '||m.id FROM ao.commands m JOIN ao.cards c ON c.id=m.card_id JOIN ao.projects p ON p.id=c.project_id
		WHERE m.status='applied' AND m.kind='move' AND NOT EXISTS (SELECT 1 FROM ao.history h WHERE h.card_id=m.card_id AND h.action='card.moved' AND h.after->>'cmd' = m.id)`,
		"applied %s has no card.moved row (what was moved from where to where, and by which role)"); err != nil {
		return nil, err
	}
	if err := add(`SELECT p.prefix||'-'||c.no, 'done, no card.done row' FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		WHERE c.state='done' AND NOT EXISTS (SELECT 1 FROM ao.history h WHERE h.card_id=c.id AND h.action='card.done')`, "%s"); err != nil {
		return nil, err
	}
	if err := add(`SELECT p.prefix||'-'||c.no, 'blocked with no card.blocked or run.cancelled row' FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		WHERE c.state='blocked' AND NOT EXISTS (SELECT 1 FROM ao.history h WHERE h.card_id=c.id AND h.action IN ('card.blocked','run.cancelled'))`, "%s"); err != nil {
		return nil, err
	}
	if err := add(`SELECT p.prefix||'-'||c.no, 'decisions: '||d.n||' approve, history: '||h.n||' gate.approved' FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		CROSS JOIN LATERAL (SELECT count(*) n FROM ao.decisions WHERE card_id=c.id AND kind='gate' AND chosen='approve') d
		CROSS JOIN LATERAL (SELECT count(*) n FROM ao.history WHERE card_id=c.id AND action='gate.approved') h WHERE d.n <> h.n`, "approvals and history disagree: %s"); err != nil {
		return nil, err
	}
	if err := add(`SELECT p.prefix||'-'||c.no, 'decisions: '||d.n||' send_back, history: '||h.n||' gate.sent_back' FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		CROSS JOIN LATERAL (SELECT count(*) n FROM ao.decisions WHERE card_id=c.id AND kind='gate' AND chosen='send_back') d
		CROSS JOIN LATERAL (SELECT count(*) n FROM ao.history WHERE card_id=c.id AND action='gate.sent_back') h WHERE d.n <> h.n`, "send-backs and history disagree: %s"); err != nil {
		return nil, err
	}
	if err := add(`SELECT p.prefix||'-'||c.no, count(*)||' re-runs for '||(h.after->>'image') FROM ao.history h JOIN ao.cards c ON c.id=h.card_id JOIN ao.projects p ON p.id=c.project_id
		WHERE h.action='card.rerun' AND h.after->>'image' IS NOT NULL GROUP BY p.prefix, c.no, h.card_id, h.after->>'image' HAVING count(*) > 1`, "an image re-ran the card more than once: %s"); err != nil {
		return nil, err
	}
	return out, nil
}

// ---- 7 ------------------------------------------------------------------------------------------------------

func onlyPermittedMoves(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	rows, err := tx.Query(ctx, `SELECT h.id, p.prefix||'-'||c.no, c.id, h.summary, h.before->>'stage', coalesce(h.before->>'gate_from',''), h.before->>'state', (h.before->>'placement')::int, (h.before->>'wfv')::bigint,
		h.after->>'stage', coalesce(h.after->>'role','')
		FROM ao.history h JOIN ao.cards c ON c.id=h.card_id JOIN ao.projects p ON p.id=c.project_id WHERE h.action='card.moved' AND h.before IS NOT NULL ORDER BY h.id`)
	if err != nil {
		return nil, err
	}
	type mv struct {
		ID, Card, WFV          int64
		Key, Summary, From, GF string
		State, To, Role        string
		Placement              int
	}
	var mvs []mv
	for rows.Next() {
		var m mv
		if err := rows.Scan(&m.ID, &m.Key, &m.Card, &m.Summary, &m.From, &m.GF, &m.State, &m.Placement, &m.WFV, &m.To, &m.Role); err != nil {
			return nil, err
		}
		mvs = append(mvs, m)
	}
	rows.Close()
	var out []Violation
	for _, m := range mvs {
		m := m
		v := func(f string, a ...any) {
			out = append(out, Violation{"only-permitted-moves", m.Key, fmt.Sprintf("history row %d (%s): ", m.ID, m.Summary) + fmt.Sprintf(f, a...)})
		}
		wfv := m.WFV
		if wfv == 0 {
			if err := tx.QueryRow(ctx, `SELECT w.current_version_id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id JOIN ao.workflows w ON w.id=p.workflow_id WHERE c.id=$1`, m.Card).Scan(&wfv); err != nil {
				return nil, err
			}
		}
		g, err := gs.get(ctx, tx, wfv)
		if err != nil {
			return nil, err
		}
		if m.From == m.To {
			v("moved from %q to itself", m.From)
		}
		allowed := false
		for _, mm := range g.moves[m.Role] {
			if mm[0] == m.From && mm[1] == m.To {
				allowed = true
			}
		}
		if !allowed {
			v("role %q has no move %s -> %s in the workflow's table", m.Role, m.From, m.To)
		}
		if m.From == g.Blocked && m.To != g.Backlog && m.To != m.GF {
			v("left Blocked for %q; the card was blocked in %q, it may only return there or go to Backlog", m.To, m.GF)
		}
		if m.To == g.Blocked && strings.HasSuffix(m.Summary, ": ") {
			v("moved to Blocked with no reason")
		}
		if m.To != g.Backlog && m.To != g.Blocked && m.State != "idle" && g.idx[m.To] > g.idx[m.GF] {
			last := g.idx[m.GF] + 1 // leaving a stage needs its exit gates; Done needs every gate on the way (design 4.9)
			if g.isDoneStage(m.To) {
				last = g.idx[m.To]
			}
			gates, err := g.gatesFor(ctx, tx, m.Card)
			if err != nil {
				return nil, err
			}
			for _, gt := range gates {
				gi, ok := g.idx[g.stageOf[gt.ID]]
				if !ok || gi < g.idx[m.GF] || gi >= last {
					continue
				}
				var n int
				if err := tx.QueryRow(ctx, `SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND gate_node_id=$2 AND placement=$3 AND chosen='approve' AND status IN ('decided','superseded')
					AND decided_at <= (SELECT at FROM ao.history WHERE id=$4)`, m.Card, gt.ID, m.Placement, m.ID).Scan(&n); err != nil {
					return nil, err
				}
				if n == 0 {
					v("moved forward to %q past the %s gate %s (%s), which had no approval in placement %d", m.To, gt.Cfg.Gate, gt.ID, gt.Cfg.Name, m.Placement)
				}
			}
		}
	}
	return out, nil
}

// ---- 8 ------------------------------------------------------------------------------------------------------

func attemptsAndLease(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	cards, err := loadCards(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []Violation
	for _, c := range cards {
		if c.Attempts < 0 || c.Attempts > MaxAttempts {
			out = append(out, c.v("attempts-and-lease", "attempts=%d, the cap is %d", c.Attempts, MaxAttempts))
		}
		if c.Lease && c.Attempts < 1 {
			out = append(out, c.v("attempts-and-lease", "a lease with no counted attempt"))
		}
		if (c.State == "idle" || c.State == "done") && (c.Attempts != 0 || c.Lease) {
			out = append(out, c.v("attempts-and-lease", "%s card holds attempts=%d lease=%v", c.State, c.Attempts, c.Lease))
		}
		for k, n := range c.Rounds {
			// a counter is never negative. Above the project's cap it can be, legitimately, in several states: the card was Blocked for it and a Re-run or a hand move
			// went on, or it went back to Backlog (a new placement resets the counters). So no upper bound is stated here; the model of the random walk compares the values.
			if n < 0 {
				out = append(out, c.v("attempts-and-lease", "round counter %s=%d is negative", k, n))
			}
		}
	}
	return out, nil
}

// ---- 9 -----------------------------------------------------------------------------------------------------

func slotsMatchRuns(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	var out []Violation
	rows, err := tx.Query(ctx, `SELECT id, status, slot_pool FROM ao.runs WHERE (slot_pool IS NOT NULL AND status NOT IN ('starting','running')) OR (slot_pool IS NULL AND status IN ('starting','running') AND kind IN ('step','gate_review'))`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var st string
		var sp *string
		rows.Scan(&id, &st, &sp)
		out = append(out, Violation{"slots-match-runs", "", fmt.Sprintf("run R-%d is %s and slot_pool=%v: a slot is held exactly by a live run", id, st, sp)})
	}
	rows.Close()
	var global *int
	if err := tx.QueryRow(ctx, `SELECT (value #>> '{}')::int FROM ao.settings WHERE key='max_agents_global'`).Scan(&global); err != nil && err != pgx.ErrNoRows {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT p.slug, p.max_agents, count(r.id) FILTER (WHERE r.slot_pool='agents') FROM ao.projects p LEFT JOIN ao.runs r ON r.project_id=p.id AND r.status IN ('starting','running') GROUP BY p.slug, p.max_agents`)
	if err != nil {
		return nil, err
	}
	total := 0
	for rows.Next() {
		var slug string
		var max, n int
		rows.Scan(&slug, &max, &n)
		total += n
		if n > max {
			out = append(out, Violation{"slots-match-runs", "", fmt.Sprintf("project %s holds %d slots, its limit is %d", slug, n, max)})
		}
	}
	rows.Close()
	if global != nil && total > *global {
		out = append(out, Violation{"slots-match-runs", "", fmt.Sprintf("%d slots held, the box limit is %d", total, *global)})
	}
	return out, nil
}

// ---- 10 ----------------------------------------------------------------------------------------------------

func wipHolders(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	cards, err := loadCards(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []Violation
	held := map[int64]int{}
	limit := map[int64]int{}
	for _, c := range cards {
		limit[c.Project] = c.WipLimit
		if c.WipHeld {
			held[c.Project]++
		}
		g, ok, err := graphOf(ctx, tx, gs, c)
		if err != nil {
			return nil, err
		}
		if !ok {
			if c.WipHeld {
				out = append(out, c.v("wip-holders", "holds WIP with no pinned graph"))
			}
			continue
		}
		n, has := g.nodes[c.Node]
		atStageNode := has && n.Type == "stage"
		if c.WipHeld && !(g.wipStage(c.Stage) || atStageNode) {
			out = append(out, c.v("wip-holders", "holds WIP in stage %q, which has none, and is not about to release it (node %q)", c.Stage, c.Node))
		}
		if c.WipHeld && (c.State == "idle" || c.State == "done") {
			out = append(out, c.v("wip-holders", "%s card holds WIP", c.State))
		}
		if c.State == "waiting_wip" && c.WipHeld {
			out = append(out, c.v("wip-holders", "waits for WIP and holds it"))
		}
		parked := c.State == "waiting_gate" || c.State == "waiting_owner" || c.State == "blocked"
		if c.WipHeld && parked {
			out = append(out, c.v("wip-holders", "waits for a person (%s) and holds WIP", c.State))
		}
		if c.WipBack && (c.WipHeld || c.State == "idle" || c.State == "done" || c.State != "blocked" && !g.wipStage(c.Stage) && !atStageNode) {
			out = append(out, c.v("wip-holders", "is kept first for a WIP place it cannot need (%s in %q, wip_held=%v)", c.State, c.Stage, c.WipHeld))
		}
		// a ready card may be on its way to take one (answered, approved, unblocked)
		if c.State != "idle" && c.State != "done" && c.State != "waiting_wip" && c.State != "ready" && !parked && g.wipStage(c.Stage) && has && !atStageNode && !c.WipHeld && !c.PlacesWait {
			out = append(out, c.v("wip-holders", "is %s at %s inside the WIP stage %q without holding WIP", c.State, c.Node, c.Stage))
		}
	}
	for p, n := range held {
		if n > limit[p] {
			out = append(out, Violation{"wip-holders", "", fmt.Sprintf("project %d: %d cards hold WIP, the limit is %d", p, n, limit[p])})
		}
	}
	return out, nil
}

// ---- 11 ----------------------------------------------------------------------------------------------------

func runNumbering(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	var out []Violation
	rows, err := tx.Query(ctx, `SELECT p.prefix||'-'||c.no, regexp_replace(r.run_key, ':a[0-9]+$', ''), count(*), max(r.attempt), count(DISTINCT r.attempt), bool_and(r.attempt = substring(r.run_key from ':a([0-9]+)$')::int)
		FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id JOIN ao.projects p ON p.id=c.project_id WHERE r.kind IN ('step','gate_review') GROUP BY 1, 2
		HAVING count(*) <> max(r.attempt) OR count(*) <> count(DISTINCT r.attempt) OR NOT bool_and(r.attempt = substring(r.run_key from ':a([0-9]+)$')::int)`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key, prefix string
		var n, max, dist int
		var agree bool
		rows.Scan(&key, &prefix, &n, &max, &dist, &agree)
		out = append(out, Violation{"run-numbering", key, fmt.Sprintf("runs of %s: %d rows, max attempt %d, %d distinct, key/attempt agree=%v", prefix, n, max, dist, agree)})
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT p.prefix||'-'||c.no, 'run R-'||r.id||' of placement '||substring(r.run_key from ':p([0-9]+):')||' > '||c.placement_seq FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id JOIN ao.projects p ON p.id=c.project_id
		WHERE r.kind IN ('step','gate_review') AND substring(r.run_key from ':p([0-9]+):')::int > c.placement_seq
		UNION ALL SELECT p.prefix||'-'||c.no, 'decision D-'||d.id||' of placement '||d.placement||' > '||c.placement_seq FROM ao.decisions d JOIN ao.cards c ON c.id=d.card_id JOIN ao.projects p ON p.id=c.project_id WHERE d.placement > c.placement_seq
		UNION ALL SELECT p.prefix||'-'||c.no, 'command '||m.id||' of placement '||m.placement||' > '||c.placement_seq FROM ao.commands m JOIN ao.cards c ON c.id=m.card_id JOIN ao.projects p ON p.id=c.project_id WHERE m.placement > c.placement_seq`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key, d string
		rows.Scan(&key, &d)
		out = append(out, Violation{"run-numbering", key, d})
	}
	rows.Close()
	return out, nil
}

// ---- 12 ----------------------------------------------------------------------------------------------------

func runsTidy(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	rows, err := tx.Query(ctx, `SELECT id, status, (ended_at IS NOT NULL), (started_at IS NOT NULL), slot_pool FROM ao.runs
		WHERE (status NOT IN ('starting','running') AND (ended_at IS NULL OR slot_pool IS NOT NULL))
		   OR (status IN ('starting','running') AND ended_at IS NOT NULL)
		   OR (status='running' AND started_at IS NULL)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Violation
	for rows.Next() {
		var id int64
		var st string
		var ended, started bool
		var sp *string
		rows.Scan(&id, &st, &ended, &started, &sp)
		out = append(out, Violation{"runs-tidy", "", fmt.Sprintf("run R-%d is %s: ended=%v started=%v slot=%v", id, st, ended, started, sp)})
	}
	return out, rows.Err()
}

// ---- 13 ----------------------------------------------------------------------------------------------------

func effectsSane(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	rows, err := tx.Query(ctx, `SELECT key, kind, status FROM ao.effects WHERE (kind='restore_point' AND status='done' AND coalesce(output->>'verified','') <> 'true')
		OR (kind='publish' AND status='done' AND ended_at IS NULL) OR (kind IN ('publish','restore_point') AND card_id IS NULL)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Violation
	for rows.Next() {
		var k, kind, st string
		rows.Scan(&k, &kind, &st)
		out = append(out, Violation{"effects-sane", "", fmt.Sprintf("effect %s (%s) is %s but not sound", k, kind, st)})
	}
	rows.Close()
	// design 4.6: a publish has a restore point newer than restore_point_max_age_minutes before it (checked again right before the publish)
	rows, err = tx.Query(ctx, `SELECT p.key FROM ao.effects p WHERE p.kind='publish' AND NOT EXISTS (SELECT 1 FROM ao.effects r WHERE r.kind='restore_point' AND r.status='done' AND r.card_id=p.card_id
			AND r.ended_at <= p.started_at AND r.ended_at > p.started_at - coalesce((SELECT (value #>> '{}')::int FROM ao.settings WHERE key='restore_point_max_age_minutes'), 60) * interval '1 minute')`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k string
		rows.Scan(&k)
		out = append(out, Violation{"effects-sane", "", fmt.Sprintf("publish %s began without a restore point newer than the limit", k)})
	}
	rows.Close()
	// design 4.6, 4.9: never a second publish without the owner's "publish again": every key made by one is paid for by a Decision the owner chose it in
	rows, err = tx.Query(ctx, `SELECT e.card_id::text FROM ao.effects e WHERE e.kind='publish' AND e.key LIKE '%:again%' GROUP BY e.card_id
		HAVING count(*) > (SELECT count(*) FROM ao.decisions d WHERE d.card_id=e.card_id AND d.kind='engine' AND d.chosen='publish again')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		rows.Scan(&c)
		out = append(out, Violation{"effects-sane", "", fmt.Sprintf("card %s has a publish started again that the owner did not choose", c)})
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT k.card_id::text FROM ao.commands k WHERE k.kind='publish_unreviewed' AND k.status='applied' GROUP BY k.card_id
		HAVING count(*) > (SELECT count(*) FROM ao.decisions d WHERE d.card_id=k.card_id AND d.kind='choice' AND d.chosen='publish' AND d.status='decided' AND d.decided_by IS NOT NULL)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		rows.Scan(&c)
		out = append(out, Violation{"effects-sane", "", fmt.Sprintf("card %s was published without another round and no Decision says so", c)})
	}
	return out, rows.Err()
}

// ---- 14 ----------------------------------------------------------------------------------------------------

func decisionsSane(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	rows, err := tx.Query(ctx, `SELECT d.id, d.kind, d.status FROM ao.decisions d
		WHERE (d.status IN ('decided','rejected') AND (d.decided_by IS NULL OR d.decided_at IS NULL))
		   OR (d.status='waiting' AND (d.decided_by IS NOT NULL OR d.decided_at IS NOT NULL))
		   OR (d.kind='gate' AND d.status='waiting')`)
	if err != nil {
		return nil, err
	}
	var out []Violation
	for rows.Next() {
		var id int64
		var k, st string
		rows.Scan(&id, &k, &st)
		out = append(out, Violation{"decisions-sane", "", fmt.Sprintf("decision D-%d (%s) is %s with inconsistent decider fields", id, k, st)})
	}
	rows.Close()
	rows, err = tx.Query(ctx, `SELECT p.prefix||'-'||c.no, d.id FROM ao.decisions d JOIN ao.cards c ON c.id=d.card_id JOIN ao.projects p ON p.id=c.project_id WHERE d.kind='engine' AND d.status='waiting' AND c.state <> 'blocked'`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key string
		var id int64
		rows.Scan(&key, &id)
		out = append(out, Violation{"decisions-sane", key, fmt.Sprintf("engine Decision D-%d waits for an answer but the card is not blocked", id)})
	}
	rows.Close()
	return out, rows.Err()
}

// ---- 2b -----------------------------------------------------------------------------------------------------

// gateDecisionsAllowed looks at every gate Decision, whatever the position of its card. (Until the gate fix round the decider was judged only for the gates of the stage the card
// works in now: an engine that approved the Refinement owner gate by itself, and a card that walked on to Done, were healthy to every invariant but the walk's model.)
func gateDecisionsAllowed(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	verdicts := map[string]string{} // card|placement|node -> the verdicts of its ok runs, space-separated
	rows, err := tx.Query(ctx, `SELECT card_id, split_part(run_key,':',3), split_part(run_key,':',4), coalesce(result->>'verdict','') FROM ao.runs WHERE status='ok' AND card_id IS NOT NULL AND run_key LIKE 'card:%'`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var card int64
		var pl, node, v string
		if err := rows.Scan(&card, &pl, &node, &v); err != nil {
			rows.Close()
			return nil, err
		}
		k := fmt.Sprintf("%d|%s|%s", card, strings.TrimPrefix(pl, "p"), node)
		verdicts[k] += " " + v
	}
	rows.Close()
	cards, err := loadCards(ctx, tx)
	if err != nil {
		return nil, err
	}
	byID := map[int64]cardRow{}
	for _, c := range cards {
		byID[c.ID] = c
	}
	rows, err = tx.Query(ctx, `SELECT d.id, d.card_id, d.gate_node_id, d.placement, d.chosen, d.status, coalesce(u.role,''), u.disabled_at IS NOT NULL, a.kind
		FROM ao.decisions d LEFT JOIN ao.users u ON u.id=d.decided_by LEFT JOIN ao.actors a ON a.id=d.decided_by
		WHERE d.kind='gate' AND d.status IN ('decided','rejected') AND d.card_id IS NOT NULL ORDER BY d.id`)
	if err != nil {
		return nil, err
	}
	type dec struct {
		id, card         int64
		node, chosen, st string
		placement        int
		role             string
		disabled         bool
		actor            *string
	}
	var ds []dec
	for rows.Next() {
		var d dec
		var node *string
		var pl *int
		if err := rows.Scan(&d.id, &d.card, &node, &pl, &d.chosen, &d.st, &d.role, &d.disabled, &d.actor); err != nil {
			rows.Close()
			return nil, err
		}
		if node != nil {
			d.node = *node
		}
		if pl != nil {
			d.placement = *pl
		}
		ds = append(ds, d)
	}
	rows.Close()
	var out []Violation
	for _, d := range ds {
		c := byID[d.card]
		g, ok, err := graphOf(ctx, tx, gs, c)
		if err != nil {
			return nil, err
		}
		bad := func(f string, a ...any) {
			out = append(out, c.v("gate-decisions-allowed", "decision D-%d at %s: "+f, append([]any{d.id, d.node}, a...)...))
		}
		gn, has := g.nodes[d.node]
		if !ok || !has || gn.Type != "gate" && gn.Type != "checks" {
			bad("names a gate the card's pinned graph does not have")
			continue
		}
		byOwner := d.role == "owner" && !d.disabled
		byEngine := d.actor != nil && *d.actor == "system"
		if d.chosen == "refused_no_evidence" || d.chosen == "refused_self_approval" {
			if !byEngine {
				bad("a refusal of an approval (no evidence, or the agent's own work) is the engine's alone")
			}
			continue
		}
		if d.chosen != "approve" && d.chosen != "send_back" {
			bad("chose %q, which is not approve or send_back", d.chosen)
			continue
		}
		if gn.Type == "checks" {
			if byOwner { // a check escalated
				continue
			}
			passed, faulted, open := 0, 0, 0
			for _, e := range g.edges {
				if e.From != d.node || e.Kind != "policy" {
					continue
				}
				switch vs := verdicts[fmt.Sprintf("%d|%d|%s", d.card, d.placement, e.To)] + " "; {
				case strings.Contains(vs, " send_back "), strings.Contains(vs, " bug "), strings.Contains(vs, " fail "):
					faulted++
				case strings.Contains(vs, " approve "), strings.Contains(vs, " pass "):
					passed++
				case vs != " ":
					open++
				}
			}
			if !byEngine || d.chosen == "approve" && (passed == 0 || open > 0) || d.chosen == "send_back" && faulted == 0 {
				bad("the Checks step was %s with %d checks passed, %d faults, %d without either (by the engine: %v)", d.chosen, passed, faulted, open, byEngine)
			}
			continue
		}
		switch gn.Cfg.Gate {
		case "owner":
			if !byOwner {
				bad("the %s gate was %s by someone who is not the owner role", gn.Cfg.Gate, d.chosen)
			}
		case "none":
			if !byEngine || d.chosen != "approve" {
				bad("a gate that asks for nothing is passed by the engine alone")
			}
		case "agent":
			if byOwner { // the reviewer escalated and the owner decided (design 4.4 step 4)
				continue
			}
			node := gn.Cfg.Consumes
			if node == "" {
				node = d.node
			}
			vs := verdicts[fmt.Sprintf("%d|%d|%s", d.card, d.placement, node)]
			want := " approve pass"
			if d.chosen == "send_back" {
				want = " send_back bug fail"
			}
			found := false
			for _, w := range strings.Fields(want) {
				found = found || strings.Contains(vs+" ", " "+w+" ")
			}
			if !byEngine || !found {
				bad("the agent gate was %s with no %s verdict of %s in placement %d on record (by the engine: %v)", d.chosen, strings.Join(strings.Fields(want), "/"), node, d.placement, byEngine)
			}
		}
	}
	return out, nil
}

// ---- 2c -----------------------------------------------------------------------------------------------------

// approvalHasEvidence: an approval the engine made for a reviewer names the reviewer's run, and that run produced what the gate asks of the reviewer itself. Written from the
// design's words only (not by calling the engine's checker), but "it ran something" is the gate's own reading (evidence.Looked), so the two cannot differ on it.
func approvalHasEvidence(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	cards, err := loadCards(ctx, tx)
	if err != nil {
		return nil, err
	}
	byID := map[int64]cardRow{}
	for _, c := range cards {
		byID[c.ID] = c
	}
	// the reviewer's SESSION: the runs of the same agent on the card in the placement of the run the approval names (one session spans several runs: a question to the owner ends a turn)
	const sessionOf = `(SELECT s.id FROM ao.runs s JOIN ao.runs r0 ON r0.id=%s WHERE s.card_id=r0.card_id AND s.agent_id=r0.agent_id AND split_part(s.run_key,':',3)=split_part(r0.run_key,':',3))`
	rows, err := tx.Query(ctx, `SELECT d.id, d.card_id, d.gate_node_id, d.placement, d.run_id,
		coalesce((SELECT split_part(r.run_key,':',3)||'|'||split_part(r.run_key,':',4) FROM ao.runs r WHERE r.id=d.run_id AND r.card_id=d.card_id),''),
		coalesce((SELECT lower(btrim(p.evidence->>'kind')) FROM ao.cards x JOIN ao.projects p ON p.id=x.project_id WHERE x.id=d.card_id),'')
		FROM ao.decisions d JOIN ao.actors a ON a.id=d.decided_by WHERE d.kind='gate' AND d.chosen='approve' AND d.status='decided' AND a.kind='system' AND d.card_id IS NOT NULL ORDER BY d.id`)
	if err != nil {
		return nil, err
	}
	type dec struct {
		id, card  int64
		node      *string
		placement *int
		run       *int64
		where     string
		kind      string // the evidence kind the card's project declares
	}
	var ds []dec
	for rows.Next() {
		var d dec
		if err := rows.Scan(&d.id, &d.card, &d.node, &d.placement, &d.run, &d.where, &d.kind); err != nil {
			rows.Close()
			return nil, err
		}
		ds = append(ds, d)
	}
	rows.Close()
	var out []Violation
	for _, d := range ds {
		c := byID[d.card]
		g, ok, err := graphOf(ctx, tx, gs, c)
		if err != nil {
			return nil, err
		}
		if !ok || d.node == nil || d.placement == nil {
			continue
		}
		gn, has := g.nodes[*d.node]
		if !has || gn.Cfg.Gate != "agent" {
			continue
		}
		own := false // the gate asks something of the reviewer itself
		for _, ev := range gn.Cfg.Evidence {
			own = own || (ev.Required && ev.Kind == "reviewer_check")
		}
		if !own {
			continue
		}
		bad := func(f string, a ...any) {
			out = append(out, c.v("approval-has-evidence", "decision D-%d at %s: "+f, append([]any{d.id, *d.node}, a...)...))
		}
		node := gn.Cfg.Consumes
		if node == "" {
			node = *d.node
		}
		if d.run == nil || d.where != fmt.Sprintf("p%d|%s", *d.placement, node) {
			bad("the approval does not name the reviewer's run of %s in placement %d", node, *d.placement)
			continue
		}
		for _, ev := range gn.Cfg.Evidence {
			if !ev.Required || ev.Kind != "reviewer_check" {
				continue
			}
			var ck struct {
				ServerNot string `json:"server_not"`
				Class     string `json:"class"`
			}
			json.Unmarshal(ev.Check, &ck)
			session, reads := fmt.Sprintf(sessionOf, "$1"), 0
			if ck.ServerNot != "" { // a read of the target: of the entry's class, on neither the notes server nor one that keeps notes
				if err := tx.QueryRow(ctx, `SELECT count(*) FROM ao.tool_calls t WHERE t.run_id IN `+session+` AND t.allowed AND t.status='ok' AND t.class=$2 AND t.server<>$3 AND NOT EXISTS (SELECT 1 FROM ao.mcp_servers k WHERE k.name=t.server AND k.keeps)`,
					*d.run, ck.Class, ck.ServerNot).Scan(&reads); err != nil {
					return nil, err
				}
				if reads > 0 {
					continue
				}
				if d.kind != "files" { // only a code-only project's reviewer may run a check instead: it has no tool server to read
					bad("the session of run R-%d made no allowed read of the target: the reviewer read nothing itself", *d.run)
					continue
				}
			}
			looked, err := evidence.Looked(ctx, tx, `r.id IN `+session, *d.run)
			if err != nil {
				return nil, err
			}
			if !looked {
				bad("Paranoia ran no command for the session of run R-%d that ended with exit code 0", *d.run)
			}
		}
	}
	return out, nil
}

// ---- fn-projenv ------------------------------------------------------------------------------------------------

func runEnvIsTheProjects(ctx context.Context, tx pgx.Tx, gs *Graphs) ([]Violation, error) {
	rows, err := tx.Query(ctx, `SELECT p.prefix||'-'||c.no, r.run_key, e.name, e.kind FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id JOIN ao.projects p ON p.id=c.project_id
		JOIN ao.env_versions ev ON ev.id=r.env_version_id JOIN ao.envs e ON e.id=ev.env_id
		WHERE e.kind <> 'retired' AND e.project_id IS DISTINCT FROM c.project_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Violation
	for rows.Next() {
		var key, run, env, kind string
		rows.Scan(&key, &run, &env, &kind)
		out = append(out, Violation{"run-env-is-the-projects", key, fmt.Sprintf("run %s ran on the env %s (%s), which is not its project's", run, env, kind)})
	}
	return out, rows.Err()
}

func placesWaitOneWay(ctx context.Context, tx pgx.Tx, _ *Graphs) ([]Violation, error) {
	rows, err := tx.Query(ctx, `WITH w AS (SELECT c.id, p.prefix||'-'||c.no AS key, c.places, 'card:'||c.uid||':p'||c.placement_seq||':' AS runs
			FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
			WHERE c.state='ready' AND c.places ? 'waiting' AND (c.places->>'placement')::int = c.placement_seq),
		names AS (SELECT w.key, x->>'Card' AS other FROM w, jsonb_array_elements(w.places->'waiting') x)
		SELECT key, 'waits for a card and is let through or has written itself' FROM w
			WHERE places ? 'passed' OR EXISTS (SELECT 1 FROM ao.runs r WHERE r.card_id=w.id AND r.mode='rw' AND starts_with(r.run_key, w.runs))
		UNION SELECT a.key, 'waits for ' || a.other || ', which waits for it' FROM names a JOIN names b ON b.key=a.other AND b.other=a.key
		ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Violation
	for rows.Next() {
		var key, detail string
		if err := rows.Scan(&key, &detail); err != nil {
			return nil, err
		}
		out = append(out, Violation{"places-wait-one-way", key, detail})
	}
	return out, rows.Err()
}

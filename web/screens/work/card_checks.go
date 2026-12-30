package work

// The "Checks" block of the card page (PAR-293): what each check of a Checks step is now, and the grades of checks that disagree about a criterion. It only reads: what a check
// is follows the runs and the history, as the engine reads them (pkg/engine/checkstep.go), and nothing is written here.

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/store"
)

type checksVM struct {
	Node, Name, Commit string
	Before             bool // the rows are of the last round: the card went back and no check has looked since
	Rows               []checkVM
}

type checkVM struct {
	Node, Name, Agent, Icon, State string
	Run                            int64
}

type checkRunRow struct {
	ID                                   int64
	Node, Round, Status, Head, Verdict   string
	Nudged, NoResult, Asking, Researched bool
}

// gateWho names who passes a gate: its approver, or on a Checks step the agents of its checks.
func gateWho(g *graph.Graph, n *graph.Node) string {
	if n.Type != graph.Checks {
		return n.Cfg.Approver
	}
	var names []string
	for _, k := range g.ChecksOf(n.ID) {
		names = append(names, k.Cfg.Agent)
	}
	return strings.Join(names, ", ")
}

// notYet is the word of the gate the card stands on before it has an answer; a Checks step is not asked for, its checks look.
func notYet(n *graph.Node) string {
	if n.Type == graph.Checks {
		return "checking"
	}
	return "not requested"
}

// checksView fills the page's Checks blocks, one for each Checks step the card has reached, and returns the page.
func (w *W) checksView(ctx context.Context, cp *cardPage, g *graph.Graph, version int64) *cardPage {
	if err := w.readCheckViews(ctx, cp, g, version); err != nil {
		slog.Warn("card page: the checks could not be read", "card", cp.Key, "error", err)
		cp.ChecksUnread = true
	}
	return cp
}

func (w *W) readCheckViews(ctx context.Context, cp *cardPage, g *graph.Graph, version int64) error {
	var raw []byte
	var uid, node, state, stage, rounds string
	if err := w.DB.QueryRow(ctx, `SELECT c.uid::text, coalesce(c.engine_node,''), c.state, c.stage_key, c.rounds::text, v.graph FROM ao.cards c, ao.workflow_versions v WHERE c.id=$1 AND v.id=$2`,
		cp.cardID, version).Scan(&uid, &node, &state, &stage, &rounds, &raw); err != nil {
		return err
	}
	full, err := graph.Parse(raw) // the workflow before the card's choice left checks out
	if err != nil {
		return err
	}
	var steps []*graph.Node
	for i := range g.Nodes {
		if g.Nodes[i].Type == graph.Checks {
			steps = append(steps, &g.Nodes[i])
		}
	}
	if len(steps) == 0 || state == "idle" {
		return nil
	}
	total := 0
	for _, v := range parseRounds([]byte(rounds)) {
		total += v
	}
	prefix := "card:" + uid + ":p" + itoa(cp.Placement) + ":"
	for _, step := range steps {
		if err := w.stepChecks(ctx, cp, g, full, step, node, state, stage, prefix, "g"+itoa(total)); err != nil {
			return err
		}
	}
	return nil
}

func (w *W) stepChecks(ctx context.Context, cp *cardPage, g, full *graph.Graph, step *graph.Node, node, state, stage, prefix, round string) error {
	var ids []string
	for _, n := range full.ChecksOf(step.ID) {
		ids = append(ids, n.ID)
	}
	rows, err := w.DB.Query(ctx, `SELECT r.id, r.node_id, split_part(r.run_key,':',5), r.status, coalesce(r.head_sha,''), coalesce(r.result->>'verdict',''),
			EXISTS (SELECT 1 FROM ao.history h WHERE h.run_id=r.id AND h.action='run.nudge'),
			EXISTS (SELECT 1 FROM ao.history h WHERE h.run_id=r.id AND h.action='check.open' AND NOT EXISTS (SELECT 1 FROM ao.history x WHERE x.card_id=r.card_id AND x.action='card.rerun' AND x.id>h.id)),
			EXISTS (SELECT 1 FROM ao.inbox_items i WHERE i.run_id=r.id AND i.kind='question' AND i.status='open'),
			EXISTS (SELECT 1 FROM ao.card_research q WHERE q.run_id=r.id AND q.state IN ('asked','running'))
		FROM ao.runs r WHERE r.card_id=$1 AND r.node_id = ANY($2) AND starts_with(r.run_key,$3) ORDER BY r.id`, cp.cardID, ids, prefix)
	if err != nil {
		return err
	}
	runs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[checkRunRow])
	if err != nil {
		return err
	}
	on := node == step.ID
	if len(runs) == 0 && !on {
		return nil
	}
	var wroteLast int64
	if err := w.DB.QueryRow(ctx, `SELECT coalesce(max(id),0) FROM ao.runs WHERE card_id=$1 AND mode='rw' AND starts_with(run_key,$2)`, cp.cardID, prefix).Scan(&wroteLast); err != nil {
		return err
	}
	at := func(key string) int {
		return slices.IndexFunc(g.Stages(), func(s graph.StageInfo) bool { return s.Key == key })
	}
	past := !on && (state == "done" || at(stage) > at(g.StageOf(step.ID))) // a card that went on keeps what its checks said
	now, round, before := shownRuns(runs, round, wroteLast, past, on, state)
	head, last := shownCommit(runs, now)
	refused, err := w.refusedStarts(ctx, cp.cardID)
	if err != nil {
		return err
	}
	view := checksVM{Node: step.ID, Name: step.Cfg.Name, Commit: head, Before: before}
	if len(view.Commit) > 8 {
		view.Commit = view.Commit[:8]
	}
	for _, n := range full.ChecksOf(step.ID) {
		k, err := w.checkRowView(ctx, cp, g, n, runs, now, head, on && !before)
		if err != nil {
			return err
		}
		latest := int64(0)
		for _, r := range runs {
			if r.Node == n.ID && now(r) {
				latest = r.ID
			}
		}
		if g.Node(n.ID) != nil && refused[engine.CheckMark(cp.Placement, n.ID, round, latest)] {
			k.Icon, k.State, k.Run = "failed", "no result", latest
		}
		view.Rows = append(view.Rows, k)
	}
	cp.Checks = append(cp.Checks, view)
	if last == 0 {
		return nil
	}
	grades, err := store.CheckGrades(ctx, w.DB, last)
	if err != nil {
		return err
	}
	for id, by := range grades {
		if slices.ContainsFunc(by, func(c store.CheckGrade) bool { return c.Passed != by[0].Passed }) {
			if cp.CritChecks == nil {
				cp.CritChecks = map[string][]store.CheckGrade{}
			}
			cp.CritChecks[id] = by
		}
	}
	return nil
}

// refusedStarts are the marks of the checks whose start was refused and that no Re-run has taken back.
func (w *W) refusedStarts(ctx context.Context, card int64) (map[string]bool, error) {
	rows, err := w.DB.Query(ctx, `SELECT h.after->>'at' FROM ao.history h WHERE h.card_id=$1 AND h.run_id IS NULL AND h.action='check.open'
		AND NOT EXISTS (SELECT 1 FROM ao.history x WHERE x.card_id=$1 AND x.action='card.rerun' AND x.id>h.id)`, card)
	if err != nil {
		return nil, err
	}
	marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	out := map[string]bool{}
	for _, m := range marks {
		out[m] = true
	}
	return out, err
}

// shownRuns says which runs the block shows: those of the card's round, or of the last round that looked when it went back or stopped at the round limit.
func shownRuns(runs []checkRunRow, round string, wroteLast int64, past, on bool, state string) (func(checkRunRow) bool, string, bool) {
	now := func(r checkRunRow) bool { return past || (r.Round == round && r.ID > wroteLast) }
	if past || len(runs) == 0 || slices.ContainsFunc(runs, now) || (on && (state != "blocked" || wroteLast >= runs[len(runs)-1].ID)) {
		return now, round, false
	}
	round = runs[len(runs)-1].Round
	return func(r checkRunRow) bool { return r.Round == round }, round, true
}

// shownCommit is the commit the shown runs looked at and the run its grades are read from.
func shownCommit(runs []checkRunRow, now func(checkRunRow) bool) (head string, last int64) {
	for _, r := range runs {
		if !now(r) {
			continue
		}
		if r.Head != "" {
			head, last = r.Head, r.ID
		} else if head == "" {
			last = r.ID
		}
	}
	return head, last
}

// checkRowView is one check's line: the run that counts now, else why there is none.
func (w *W) checkRowView(ctx context.Context, cp *cardPage, g *graph.Graph, n *graph.Node, runs []checkRunRow, now func(checkRunRow) bool, head string, on bool) (checkVM, error) {
	k := checkVM{Node: n.ID, Name: n.Cfg.Name, Agent: n.Cfg.Agent, Icon: "queued", State: "not started"}
	if on {
		k.State = "waits for a slot"
	}
	var cur *checkRunRow
	judged := false // a verdict of an earlier round, or on an earlier commit
	for i := range runs {
		r := &runs[i]
		switch {
		case r.Node != n.ID:
		case now(*r) && (head == "" || r.Head == head || r.Head == ""):
			cur = r
		case r.Status == "ok" && r.Verdict != "":
			judged, k.Run = true, r.ID
		}
	}
	switch {
	case g.Node(n.ID) == nil:
		k.State, k.Run = "left out for this card", 0
	case cur != nil:
		k.Run = cur.ID
		k.Icon, k.State = checkWords(*cur, k.State)
	case judged:
		k.State = "runs again: new commit"
	default:
		var wrote bool
		if err := w.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id WHERE r.card_id=$1 AND r.mode='rw' AND a.name=$2)`, cp.cardID, n.Cfg.Agent).Scan(&wrote); err != nil {
			return k, err
		}
		if wrote {
			k.Icon, k.State = "failed", "no result: this agent built on the card"
		}
	}
	return k, nil
}

// checkWords are the icon and words of a check's run of this round; idle is what it says when the run does not count and the check starts again.
func checkWords(r checkRunRow, idle string) (icon, words string) {
	if r.NoResult {
		return "failed", "no result"
	}
	switch r.Status {
	case "starting":
		return "running", "starting"
	case "running":
		return "running", "running"
	case "parked":
		if r.Asking {
			return "waiting", "asks the owner"
		}
		if r.Researched {
			return "waiting", "waits for the researcher"
		}
	case "ok":
		switch {
		case (r.Verdict == "approve" || r.Verdict == "pass") && !r.Nudged:
			return "ok", "passed"
		case r.Verdict == "send_back" || r.Verdict == "bug" || r.Verdict == "fail":
			return "failed", "fault"
		case r.Verdict == "escalate":
			return "waiting", "escalated to the owner"
		}
	}
	return "queued", idle
}

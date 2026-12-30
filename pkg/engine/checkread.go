package engine

// What each check of a Checks step is, read from its runs and the history (PAR-293). checkstep.go decides what follows.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/ready"
)

// readChecks is what each check of the step is now. It records what it finds once (a nudge, a check with no result), so reading it again says the same.
func (e *eng) readChecks(ctx context.Context, tx Tx, c *card, g *graph.Graph, step *graph.Node) *checksNow {
	s := &checksNow{}
	var ids []string
	for _, n := range g.ChecksOf(step.ID) {
		ids = append(ids, n.ID)
		s.list = append(s.list, &stepCheck{n: n})
	}
	placement := fmt.Sprintf("card:%s:p%d:", c.UID, c.Placement)
	rows, err := tx.Query(ctx, `SELECT r.node_id, r.id, r.run_key, r.container_name, r.kind, a.name, p.name, r.model, r.started_at, r.status, coalesce(r.head_sha,''),
			coalesce(r.result->>'verdict',''), coalesce(r.result->>'summary','')
		FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id JOIN ao.providers p ON p.id=r.provider_id
		WHERE r.card_id=$1 AND r.node_id = ANY($2) AND starts_with(r.run_key,$3) AND split_part(r.run_key,':',5)=$4
			AND r.id > coalesce((SELECT max(w.id) FROM ao.runs w WHERE w.card_id=$1 AND w.mode='rw' AND starts_with(w.run_key,$3)),0)
		ORDER BY r.id`, c.ID, ids, placement, fmt.Sprintf("g%d", c.totalRounds()))
	if err != nil {
		panic(err)
	}
	all := map[string][]checkRun{}
	var node string
	var r checkRun
	if _, err := pgx.ForEachRow(rows, []any{&node, &r.ID, &r.Key, &r.Name, &r.Kind, &r.Agent, &r.Provider, &r.Model, &r.StartedAt, &r.Status, &r.Head, &r.Verdict, &r.Summary}, func() error {
		all[node] = append(all[node], r)
		return nil
	}); err != nil {
		panic(err)
	}
	var newest int64
	for _, runs := range all {
		for _, r := range runs {
			if r.Head != "" && r.ID > newest {
				newest, s.head = r.ID, r.Head
			}
		}
	}
	noRepo := e.noRepository(ctx, tx, c)
	for _, k := range s.list {
		runs := all[k.n.ID]
		if len(runs) == 0 {
			k.state = checkToStart
			var wrote bool
			tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.runs w JOIN ao.agents a ON a.id=w.agent_id WHERE w.card_id=$1 AND w.mode='rw' AND a.name=$2)`, []any{c.ID, k.n.Cfg.Agent}, &wrote)
			if wrote {
				k.state, k.why, k.builder = checkNoResult, fmt.Sprintf("%s had a run with write access on this card, and who built the change cannot check it", k.n.Cfg.Agent), true
			} else {
				e.couldNotStart(ctx, tx, c, k)
			}
			continue
		}
		k.run = runs[len(runs)-1]
		var seen []int64 // the runs whose evidence counts: this check's, this round, this commit
		for _, r := range runs {
			if r.Head == s.head {
				seen = append(seen, r.ID)
			}
		}
		e.judgeCheck(ctx, tx, c, step, k, s.head, noRepo, seen)
		if k.state == checkToStart {
			e.couldNotStart(ctx, tx, c, k)
		}
	}
	return s
}

// noResult makes the check one with no result, as its check.open row says.
func (k *stepCheck) noResult(why string, after []byte) {
	var a struct{ Href, Label, Tag string }
	json.Unmarshal(after, &a)
	k.state, k.why, k.tag, k.fix = checkNoResult, why, a.Tag, ready.Fix{Href: a.Href, Label: a.Label}
}

// couldNotStart turns a check that is due back into one with no result when its start was refused and no Re-run has come since.
func (e *eng) couldNotStart(ctx context.Context, tx Tx, c *card, k *stepCheck) {
	var summary string
	var after []byte
	err := tx.QueryRow(ctx, `SELECT h.summary, h.after::text FROM ao.history h WHERE h.card_id=$1 AND h.run_id IS NULL AND h.action=$2 AND h.after->>'at'=$3
		AND NOT EXISTS (SELECT 1 FROM ao.history x WHERE x.card_id=$1 AND x.action='card.rerun' AND x.id>h.id) ORDER BY h.id DESC LIMIT 1`, c.ID, checkOpen, checkMark(c, k)).Scan(&summary, &after)
	if err == nil {
		k.noResult(summary, after)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		panic(err)
	}
}

// judgeCheck says what a check with a run in this round is.
func (e *eng) judgeCheck(ctx context.Context, tx Tx, c *card, step *graph.Node, k *stepCheck, head string, noRepo bool, seen []int64) {
	r := k.run
	switch r.Status {
	case "starting":
		k.state = checkStarting
		return
	case "running":
		k.state = checkRunning
		return
	}
	var summary string
	var after []byte
	var rerun bool
	err := tx.QueryRow(ctx, `SELECT h.summary, coalesce(h.after::text,'{}'), EXISTS (SELECT 1 FROM ao.history x WHERE x.card_id=$1 AND x.action='card.rerun' AND x.id>h.id)
		FROM ao.history h WHERE h.run_id=$2 AND h.action=$3 ORDER BY h.id DESC LIMIT 1`, c.ID, r.ID, checkOpen).Scan(&summary, &after, &rerun)
	switch {
	case err == nil && rerun:
		k.state = checkToStart
		return
	case err == nil:
		k.noResult(summary, after)
		return
	case !errors.Is(err, pgx.ErrNoRows):
		panic(err)
	}
	noResult := func(why string) {
		k.state, k.why = checkNoResult, why
		e.checkRow(tx, c, r.ID, checkOpen, why, nil)
	}
	switch r.Status {
	case "parked":
		var title string
		err := tx.QueryRow(ctx, `SELECT title FROM ao.inbox_items WHERE run_id=$1 AND kind='question' AND status='open' ORDER BY id DESC LIMIT 1`, r.ID).Scan(&title)
		if err == nil {
			k.state, k.title = checkAsking, title
			return
		} else if !errors.Is(err, pgx.ErrNoRows) {
			panic(err)
		}
		var open bool
		tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.card_research q JOIN ao.runs a ON a.id=q.run_id WHERE q.card_id=$1 AND a.node_id=$2 AND q.state IN ('asked','running'))`, []any{c.ID, k.n.ID}, &open)
		k.state = checkToStart
		if open {
			k.state = checkResearching
		}
	case "ok":
		switch {
		case r.Head == "" && !noRepo:
			noResult("its run has no known commit, so what it looked at is not known")
		case r.Head != head:
			k.state = checkToStart
		case r.Verdict == "approve" || r.Verdict == "pass":
			e.judgeApproval(ctx, tx, c, step, k, seen, noResult)
		case r.Verdict == "send_back" || r.Verdict == "bug" || r.Verdict == "fail":
			k.state = checkFault
		case r.Verdict == "escalate":
			k.state = checkEscalated
		default:
			noResult(fmt.Sprintf("its verdict %q is not approve, send_back or escalate", r.Verdict))
		}
	default: // failed, timed out, lost, stopped, cancelled: run again, unless it was recorded as having no result
		k.state = checkToStart
		var until *time.Time
		if err := tx.QueryRow(ctx, `SELECT (after->>'until')::timestamptz FROM ao.history WHERE run_id=$1 AND action IN ($2,$3) ORDER BY id DESC LIMIT 1`, r.ID, checkWait, checkNotReady).Scan(&until); err == nil && until != nil {
			k.notBefore = *until
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			panic(err)
		}
	}
}

// judgeApproval passes a check that approved only with the evidence the step asks of it, asking once for what is missing.
func (e *eng) judgeApproval(ctx context.Context, tx Tx, c *card, step *graph.Node, k *stepCheck, seen []int64, noResult func(string)) {
	r := k.run
	missing := e.checkEvidence(ctx, tx, c, step, k.n.ID, seen)
	var nudged bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.history WHERE run_id=$1 AND action='run.nudge')`, []any{r.ID}, &nudged)
	switch {
	case len(missing) == 0:
		k.state = checkPassed
	case nudged:
		k.state = checkToStart
	case e.nudgeLeft(tx, c, r.Key):
		k.state = checkToStart
		e.histNudge(tx, c, r.ID, "approved without the evidence the step asks for, asking once",
			"You approved, but your own work does not show the evidence the step asks for: "+strings.Join(missing, "; ")+". Do those checks yourself with your tools, then submit your verdict again.")
	default:
		noResult("it approved, but its runs lack the evidence the step asks for (it was asked once): " + strings.Join(missing, "; "))
	}
}

// checkEvidence is what the step's evidence made by this check still lacks in the runs that count.
func (e *eng) checkEvidence(ctx context.Context, tx Tx, c *card, step *graph.Node, check string, runs []int64) []string {
	if e.d.Evidence == nil {
		return nil
	}
	own := *step
	own.Cfg.Evidence = nil
	for _, ev := range step.Cfg.Evidence {
		if ev.MadeBy == check {
			own.Cfg.Evidence = append(own.Cfg.Evidence, ev)
		}
	}
	missing, err := e.d.Evidence.CheckRuns(ctx, tx.Tx, c.ID, &own, runs)
	if err != nil {
		panic(err)
	}
	return missing
}

// noRepository says the card's project keeps no repository, so a run without a commit is no fault. With no record at all, it is one only while no run of the card had a commit.
func (e *eng) noRepository(ctx context.Context, tx Tx, c *card) bool {
	if e.d.Evidence != nil {
		none, known, err := e.d.Evidence.NoRepository(ctx, tx.Tx, c.ID)
		if err != nil {
			panic(err)
		}
		if known {
			return none
		}
	}
	var headed bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.runs WHERE card_id=$1 AND head_sha IS NOT NULL)`, []any{c.ID}, &headed)
	return !headed
}

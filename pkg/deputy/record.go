package deputy

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/evidence"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/proof"
)

// Verdicts are the words a check may record.
var Verdicts = []string{"pass", "fail", "cannot_check"}

// Admit is the rule of who records which verdict (decision ORCH): a check run any of the three; a chat turn fail or cannot_check only, never pass: a pass rests on a reading the
// product made of a check run (start_check starts one from chat).
func Admit(kind, verdict string) error {
	ok := false
	for _, v := range Verdicts {
		ok = ok || v == verdict
	}
	switch {
	case !ok:
		return fmt.Errorf("verdict must be one of %s", strings.Join(Verdicts, ", "))
	case kind == "chat" && verdict == "pass":
		return fmt.Errorf("refused: a pass is not recorded from chat. A pass rests on a reading the product makes of a check run: start one with start_check, and that run records its own verdict. From chat you may record fail or cannot_check")
	case kind != "chat" && kind != "check":
		return fmt.Errorf("refused: only a check run or a chat turn records a check")
	}
	return nil
}

// Record is the calling run's verdict on a Done card: a check run's typed result when the run ends (finish), or record_check from chat. A check run records only on its own attempt, once; a chat turn of the deputy-owner records a new attempt marked
// "from chat" (fail or cannot_check: Admit; never while a check is open). A check run's pass is stored only on a reading the product made itself (reading): for a files project at
// once; for a web project it is a claim, settled by SettleClaims once the proxy log of the run has been read.
func (c *Checks) Record(ctx context.Context, by Caller, key, verdict, summary, evidence string) (string, error) {
	if err := Admit(by.Kind, verdict); err != nil {
		return "", err
	}
	if strings.TrimSpace(summary) == "" {
		return "", fmt.Errorf("a check needs a summary: what you looked at and what you saw")
	}
	k, err := c.card(ctx, key)
	if err != nil {
		return "", fmt.Errorf("refused: %w", err)
	}
	if by.Kind == "chat" {
		var rowID int64
		err := c.DB.QueryRow(ctx, `INSERT INTO ao.deputy_checks(card_id, placement, attempt, run_id, from_chat, started_by)
			SELECT $1, $2, coalesce(max(attempt),0)+1, $3, true, (SELECT id FROM ao.actors WHERE name=$4) FROM ao.deputy_checks WHERE card_id=$1 AND placement=$2
			HAVING NOT coalesce(bool_or(verdict IS NULL), false) ON CONFLICT DO NOTHING RETURNING id`, k.id, k.placement, by.RunID, Agent).Scan(&rowID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("refused: a check of %s is queued or in flight; its own run records it", key)
		} else if err != nil {
			return "", err
		}
		if err := c.settle(ctx, rowID, key, verdict, "From chat. "+summary, evidence, Agent, false); err != nil {
			return "", err
		}
		return fmt.Sprintf("Recorded from chat: %s on %s (placement %d).", verdict, key, k.placement), nil
	}
	var rowID int64
	var other string
	err = c.DB.QueryRow(ctx, `SELECT d.id, p.prefix||'-'||x.no FROM ao.deputy_checks d JOIN ao.cards x ON x.id=d.card_id JOIN ao.projects p ON p.id=x.project_id
		WHERE d.run_id=$1 AND d.verdict IS NULL AND d.claim IS NULL`, by.RunID).Scan(&rowID, &other)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("refused: run R-%d has no open check (its verdict is recorded or claimed, or it is not a check run); a recorded verdict does not change", by.RunID)
	} else if err != nil {
		return "", err
	}
	if other != key {
		return "", fmt.Errorf("refused: run R-%d checks %s, not %s", by.RunID, other, key)
	}
	if verdict != "pass" {
		if err := c.settle(ctx, rowID, key, verdict, summary, evidence, Agent, false); err != nil {
			return "", err
		}
		return fmt.Sprintf("Recorded: %s on %s (placement %d).", verdict, key, k.placement), nil
	}
	pending, missing, err := c.reading(ctx, k, by.RunID)
	switch {
	case err != nil:
		return "", err
	case missing != "":
		if err := c.settle(ctx, rowID, key, "cannot_check", unconfirmed(missing)+summary, evidence, Agent, false); err != nil {
			return "", err
		}
		return fmt.Sprintf("Stored as cannot_check on %s, not pass: %s.", key, missing), nil
	case pending != "":
		if err := c.claim(ctx, rowID, key, summary, evidence, pending); err != nil {
			return "", err
		}
		return fmt.Sprintf("Claimed pass on %s; it is pending, not a verdict yet: it is stored as pass once this run has ended and the proxy log shows your request to %s, else as cannot_check.", key, pending), nil
	}
	if err := c.settle(ctx, rowID, key, "pass", summary, evidence, Agent, false); err != nil {
		return "", err
	}
	return fmt.Sprintf("Recorded: pass on %s (placement %d).", key, k.placement), nil
}

// unconfirmed is the one sentence for a pass the deputy-owner reported and the product could not confirm: what is missing, and what was stored. It leads the check's summary.
func unconfirmed(why string) string {
	return "The deputy-owner reported pass, but the product could not confirm it: " + why + ". Stored as cannot_check, not pass. "
}

// reading is the product's own reading a check run's pass rests on, for the project's evidence kind (pkg/proof's declaration). Web: a request from this run to the project's host,
// as the egress proxy saw it; that is known only after the run (pending names the host). Files: this run's own get_card call on the card (its ao.tool_calls row, ok) after the
// card's published change was recorded (evidence.PublishedChange: a diff, a done publish after it, recorded whole), and for a change get_card shows cut, get_change calls for every part of it
// (unreadParts). Any other kind: none. missing says in words what a pass lacks.
func (c *Checks) reading(ctx context.Context, k card, runID int64) (pending, missing string, err error) {
	var raw []byte
	if err := c.DB.QueryRow(ctx, `SELECT evidence FROM ao.projects WHERE id=$1`, k.project).Scan(&raw); err != nil {
		return "", "", err
	}
	switch d := proof.Parse(raw); d.Kind {
	case "web":
		host := hostOf(d.URL)
		if host == "" {
			return "", "the project declares the evidence kind web without an address", nil
		}
		if c.Observer == nil {
			return "", "no observed request to " + host + " from this check run (this app has no record of requests)", nil
		}
		return host, "", nil
	case "files":
		ch, err := evidence.PublishedChange(ctx, c.DB, k.id)
		if err != nil {
			return "", "", err
		}
		switch {
		case !ch.Published:
			return "", "the card has no change that landed: " + ch.Why, nil
		case ch.Capped:
			return "", "the product's record holds only the first 200000 bytes of the card's change, and no pass can rest on a part of it", nil
		}
		diffAt := &ch.At
		var read bool
		if err := c.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.tool_calls WHERE run_id=$1 AND server='deputy_tools' AND tool='get_card' AND status='ok' AND NOT coalesce(is_error,false)
			AND args_redacted->>'card'=$2 AND at > $3)`, runID, k.key(), *diffAt).Scan(&read); err != nil {
			return "", "", err
		}
		if !read {
			return "", "this check run did not read the card (get_card) after its changed files were recorded", nil
		}
		if ch.Cut {
			missing, err = c.unreadParts(ctx, k, runID, ch)
		}
		return "", missing, err
	default:
		return "", fmt.Sprintf("the project declares no evidence kind the product can read (%q), so no pass rests on the product's own record", d.Kind), nil
	}
}

// unreadParts says in words which parts of a cut change this run has no good get_change call for ("" when it has them all), counted from the run's own ao.tool_calls rows.
func (c *Checks) unreadParts(ctx context.Context, k card, runID int64, ch evidence.Change) (string, error) {
	var unread []int
	if err := c.DB.QueryRow(ctx, `SELECT coalesce(array_agg(n), '{}') FROM generate_series(1, $4::int) n WHERE NOT EXISTS (SELECT 1 FROM ao.tool_calls t WHERE t.run_id=$1 AND t.server='deputy_tools'
		AND t.tool='get_change' AND t.status='ok' AND NOT coalesce(t.is_error,false) AND t.args_redacted->>'card'=$2 AND t.at > $3
		AND CASE WHEN jsonb_typeof(t.args_redacted->'part')='number' THEN (t.args_redacted->>'part')::numeric END = n)`, runID, k.key(), ch.At, len(ch.Parts)).Scan(&unread); err != nil {
		return "", err
	}
	if len(unread) == 0 {
		return "", nil
	}
	word := "part"
	if len(unread) > 1 {
		word = "parts"
	}
	nos := make([]string, len(unread))
	for i, n := range unread {
		nos[i] = strconv.Itoa(n)
	}
	return fmt.Sprintf("the card's change is over %d bytes, so get_card shows it cut, and this check run did not read %s %s of %d of it (get_change)", evidence.ChangeCut, word, strings.Join(nos, ", "), len(ch.Parts)), nil
}

// ClaimOutcome is the one rule that settles a claimed web pass: once the proxy log has been read past the run's window (covered), a pass if the request was seen, else cannot_check;
// while it has not, the claim waits, until overdue. settled false: wait.
func ClaimOutcome(covered, seen, overdue bool, host string, wait time.Duration) (verdict, why string, settled bool) {
	switch {
	case covered && seen:
		return "pass", "", true
	case covered:
		return "cannot_check", "no observed request to " + host + " from this check run", true
	case overdue:
		return "cannot_check", fmt.Sprintf("the proxy log of this check run was not read within %s of its end, so no request to %s could be observed", wait, host), true
	}
	return "", "", false
}

// SettleClaims settles the claimed web passes whose check run has ended (ClaimOutcome). Tick calls it; it returns how many it settled.
func (c *Checks) SettleClaims(ctx context.Context) (int, error) {
	wait := c.ClaimWait
	if wait <= 0 {
		wait = 10 * time.Minute
	}
	rows, err := c.DB.Query(ctx, `SELECT d.id, p.prefix||'-'||k.no, d.run_id, coalesce(r.ended_at, now()), p.evidence, d.summary, d.evidence FROM ao.deputy_checks d JOIN ao.runs r ON r.id=d.run_id
		JOIN ao.cards k ON k.id=d.card_id JOIN ao.projects p ON p.id=k.project_id WHERE d.verdict IS NULL AND d.claim IS NOT NULL AND r.status NOT IN ('starting','running') ORDER BY d.id`)
	if err != nil {
		return 0, err
	}
	type claimed struct {
		id, run                int64
		key, summary, evidence string
		ended                  time.Time
		ev                     []byte
	}
	var cs []claimed
	for rows.Next() {
		var x claimed
		if err := rows.Scan(&x.id, &x.key, &x.run, &x.ended, &x.ev, &x.summary, &x.evidence); err != nil {
			rows.Close()
			return 0, err
		}
		cs = append(cs, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, x := range cs {
		host := hostOf(proof.Parse(x.ev).URL)
		var covered, seen bool
		if c.Observer != nil {
			if covered, err = c.Observer.Covered(ctx, x.run); err == nil && covered {
				seen, err = c.Observer.Observed(ctx, x.run, host)
			}
			if err != nil {
				log.Printf("deputy: the proxy record of R-%d: %v", x.run, err)
				continue
			}
		}
		verdict, why, settled := ClaimOutcome(covered, seen, time.Since(x.ended) > wait, host, wait)
		if !settled {
			continue
		}
		summary, actor := x.summary, Agent
		if verdict != "pass" {
			summary, actor = unconfirmed(why)+summary, "system"
		}
		if err := c.settle(ctx, x.id, x.key, verdict, summary, x.evidence, actor, true); err == nil {
			n++
		}
	}
	return n, nil
}

// claim stores a check run's pass as a claim on its open attempt (no verdict, no alert), with a history line attributed to the deputy-owner.
func (c *Checks) claim(ctx context.Context, rowID int64, key, summary, evidence, host string) error {
	tx, err := c.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var run *int64
	var card, project int64
	err = tx.QueryRow(ctx, `UPDATE ao.deputy_checks d SET claim='pass', summary=$2, evidence=$3, claimed_at=now() FROM ao.cards k WHERE d.id=$1 AND d.verdict IS NULL AND d.claim IS NULL AND k.id=d.card_id
		RETURNING d.run_id, d.card_id, k.project_id`, rowID, summary, evidence).Scan(&run, &card, &project)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("refused: this check is recorded or claimed already; a recorded verdict does not change")
	} else if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, project_id, card_id, run_id, summary) VALUES ((SELECT id FROM ao.actors WHERE name=$1),'card','deputy.claim',$2,$3,$4,$5)`,
		Agent, project, card, run, fmt.Sprintf("deputy-owner claims pass on %s; pending until the proxy log shows its request to %s. %s", key, host, cut.Keep(summary))); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// settle writes the verdict of an open attempt, once: a recorded attempt is not changed (the table's trigger holds it too). claimed says which open attempt it settles: one with a
// claimed pass (SettleClaims) or one without (every other path), so the end of a run that claimed a pass never overwrites the claim. It writes the card's history attributed to
// `actor` (the deputy-owner, or the system for a check that could not run), and raises the card's alert on fail or cannot_check, resolving it on pass.
func (c *Checks) settle(ctx context.Context, rowID int64, key, verdict, summary, evidence, actor string, claimed bool) error {
	tx, err := c.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var run *int64
	var card, project int64
	err = tx.QueryRow(ctx, `UPDATE ao.deputy_checks d SET verdict=$2, summary=$3, evidence=$4, recorded_at=now() FROM ao.cards k WHERE d.id=$1 AND d.verdict IS NULL AND (d.claim IS NOT NULL)=$5
		AND k.id=d.card_id RETURNING d.run_id, d.card_id, k.project_id`, rowID, verdict, summary, evidence, claimed).Scan(&run, &card, &project)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("refused: this check is recorded or claimed already; a recorded verdict does not change")
	} else if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, project_id, card_id, run_id, summary) VALUES ((SELECT id FROM ao.actors WHERE name=$1),'card','deputy.check',$2,$3,$4,$5)`,
		actor, project, card, run, fmt.Sprintf("deputy-owner check: %s. %s", verdict, cut.Keep(summary))); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if c.Alerts != nil {
		akey := "deputy-check:" + key
		if verdict == "pass" {
			err = c.Alerts.Resolve(ctx, akey)
		} else {
			err = c.Alerts.Raise(ctx, project, akey, fmt.Sprintf("Deputy-owner check of %s: %s. %s", key, strings.ReplaceAll(verdict, "_", " "), truncate(summary, 300)), "deputy_check")
		}
		if err != nil {
			log.Printf("deputy: alert for %s: %v", key, err)
		}
	}
	return nil
}

package engine

// The publish queue of a code project (PAR-132). Its merge is fast-forward only, so two approved cards updated at the same time outdate each other. One card at a time takes a project's turn:
// it alone brings its branch up to date, waits for the checks and merges. The queue is the cards live at Publish, never the effects' status: a Blocked or hand-moved card leaves its effect
// `started`. The effect's output keeps, beside the pushed head: `turn` (who holds it) and `aside` (the card waits for a person, so it is not in the queue).

import (
	"fmt"
	"strings"
)

// liveAtPublish joins a card m to the publish effect f of its present visit of its present node.
const liveAtPublish = `ao.cards m JOIN ao.effects f ON f.card_id=m.id AND f.kind='publish' AND starts_with(f.key, 'card:'||m.uid||':p'||m.placement_seq||':'||m.engine_node||':g')
	AND f.key ~ (':v'||m.gate_seq||':publish(:again[0-9]+)?$') AND m.state <> 'waiting_wip' AND m.state IN ` + actionable

// publishTurn says which card c waits for, by its key; "" means c looks at the code host now: it holds the turn, it waits for a person beside the queue, or the project has no code host.
func (e *eng) publishTurn(tx Tx, c *card, key string) string {
	if e.d.Branches == nil {
		return ""
	}
	var queued bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.effects WHERE card_id=$1 AND kind='restore_point' AND status='done' AND output->>'branch'<>'')
		AND NOT EXISTS (SELECT 1 FROM ao.effects WHERE key=$2 AND coalesce(output ? 'aside', false))`, []any{c.ID, key}, &queued)
	if !queued {
		return ""
	}
	tx.X(`SELECT pg_advisory_xact_lock(727003, $1::int)`, c.Project)
	var first int64
	var no, prefix string
	tx.Q1(`SELECT m.id, m.no::text, p.prefix FROM `+liveAtPublish+` JOIN ao.projects p ON p.id=m.project_id
		WHERE m.project_id=$1 AND NOT coalesce(f.output ? 'aside', false) ORDER BY f.output->>'turn', f.started_at, m.id LIMIT 1`, []any{c.Project}, &first, &no, &prefix)
	if first != c.ID {
		return prefix + "-" + no
	}
	// one effect of the project has a turn: a card that comes back (Re-run) does not take it from the one that has it now
	tx.X(`UPDATE ao.effects SET output=output-'turn' WHERE project_id=$1 AND kind='publish' AND key<>$2 AND output ? 'turn'`, c.Project, key)
	tx.X(`UPDATE ao.effects SET output=coalesce(output,'{}')||jsonb_build_object('turn', clock_timestamp()) WHERE key=$1 AND NOT coalesce(output ? 'turn', false)`, key)
	return ""
}

// wakeQueue makes the other cards at Publish look at once: the turn may be free. (Each looks again by itself in DecisionRecheck anyway.)
func (e *eng) wakeQueue(tx Tx, c *card) {
	tx.X(`UPDATE ao.cards SET due_at=now() WHERE id IN (SELECT m.id FROM `+liveAtPublish+` WHERE m.project_id=$1 AND m.id<>$2 FOR UPDATE OF m SKIP LOCKED)`, c.Project, c.ID)
}

// stepAside takes a card that waits for a person out of the queue.
func (e *eng) stepAside(tx Tx, c *card, key string) {
	if tx.X(`UPDATE ao.effects SET output=(coalesce(output,'{}')-'turn')||'{"aside":true}' WHERE key=$1 AND NOT coalesce(output ? 'aside', false)`, key).RowsAffected() > 0 {
		e.wakeQueue(tx, c)
	}
}

// baseMoved is a merge the host did not take because main or the branch moved: never a failure. The next look brings the branch up to date; a card that had stood aside joins at the back.
func (e *eng) baseMoved(tx Tx, c *card, key, words string) {
	tx.X(`UPDATE ao.effects SET output=(coalesce(output,'{}')-'aside')||'{"head":""}',
		started_at=CASE WHEN coalesce(output ? 'aside', false) THEN clock_timestamp() ELSE started_at END WHERE key=$1`, key)
	e.recheck(tx, c, words)
}

// broughtUp starts the conflict count again after a clean update, and keeps on the card's history which commit of main was brought into its branch and which numbered files that renamed, once.
func (e *eng) broughtUp(tx Tx, c *card, head, base string, moved [][2]string, clean bool) {
	if clean {
		e.restart(tx, c, conflictRounds)
	}
	if base == "" {
		return
	}
	words := fmt.Sprintf("main at %.12s was brought into the card's branch, which is now at %.12s: the update adds only main's commits", base, head)
	if len(moved) > 0 {
		var names []string
		for _, m := range moved {
			names = append(names, m[0]+" is now "+m[1])
		}
		words = fmt.Sprintf("main at %.12s was brought into the card's branch, which is now at %.12s: %s, because main already holds that number or a higher one. Beside main's commits the update changes only these names and the card's lines that say them",
			base, head, strings.Join(names, ", "))
	}
	e.histOnce(tx, c, "connector.updated", words)
}

// histOnce puts a gate line on the card's history unless it holds those words already.
func (e *eng) histOnce(tx Tx, c *card, action, words string) {
	var had bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.history WHERE card_id=$1 AND action=$2 AND summary=$3)`, []any{c.ID, action, words}, &had)
	if !had {
		e.hist(tx, 0, "gate", action, c, 0, words)
	}
}

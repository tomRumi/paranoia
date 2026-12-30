package engine

// A card that a merge conflict alone sent back gets only the merge checked again (PAR-298). The look at the checks finds, for each judging step, whether only main was merged since
// its last pass; the step's next brief says so (pkg/render). Publish still wants every commit seen (judged.go).

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
)

// mergedSince asks git, outside any transaction. A step it cannot show this for gets the full check.
func (e *eng) mergedSince(ctx context.Context, slug, head string, steps []judgeStep) map[string]contract.MergeStep {
	out := map[string]contract.MergeStep{}
	for _, s := range steps {
		if s.Seen == "" || s.Seen == head {
			continue
		}
		hand, merged, err := e.d.Branches.HandMerge(ctx, slug, head, s.Seen)
		if err != nil {
			log.Printf("engine: %s: the merges since step %s passed could not be read, it checks everything: %v", slug, s.Node, err)
			continue
		}
		if merged {
			out[s.Node] = contract.MergeStep{Passed: s.Seen, Hand: hand}
		}
	}
	return out
}

// noteMergeOnly keeps, of those, the steps since whose pass a merge conflict is the one thing that sent the card back, and says so on the card.
func (e *eng) noteMergeOnly(tx Tx, c *card, g *graph.Graph, head string, merged map[string]contract.MergeStep) {
	for node, m := range merged {
		var only bool
		// >=: a check that refuses the commit does so in the transaction that ends its run
		tx.Q1(`WITH passed AS (SELECT max(coalesce(ended_at, created_at)) AS at FROM ao.runs WHERE card_id=$1 AND status='ok' AND head_sha=$2 AND starts_with(run_key, $3)),
				back AS (SELECT h.action, h.after->>'back' AS kind FROM ao.history h, passed WHERE h.card_id=$1 AND h.at >= passed.at
					AND (h.action IN ('gate.sent_back','gate.evidence_missing','connector.sent_back','publish.unseen','card.moved') OR h.action='card.routed' AND h.after ? 'back'))
			SELECT EXISTS (SELECT 1 FROM back) AND NOT EXISTS (SELECT 1 FROM back WHERE action='card.moved' OR kind IS DISTINCT FROM 'conflict')`,
			[]any{c.ID, m.Passed, fmt.Sprintf("card:%s:p%d:%s:", c.UID, c.Placement, node)}, &only)
		if !only {
			delete(merged, node)
		}
	}
	if len(merged) == 0 {
		tx.X(`UPDATE ao.cards SET merge_only=NULL WHERE id=$1`, c.ID)
		return
	}
	var names, nodes []string
	for node := range merged {
		nodes = append(nodes, node)
	}
	slices.Sort(nodes)
	var body strings.Builder
	for _, node := range nodes {
		m := merged[node]
		words := fmt.Sprintf("%s passed %.12s", g.Node(node).Cfg.Name, m.Passed)
		names = append(names, words)
		fmt.Fprintf(&body, "%s. Settled by hand in the merges of main since then:\n%s\n\n", words, orNothing(m.Hand))
	}
	title := fmt.Sprintf("%s since %s", contract.MergeOnlyTitle, strings.Join(names, ", "))
	e.ciEvidence(tx, c, title, body.String(), "", true)
	e.histOnce(tx, c, "connector.merge_only", title+fmt.Sprintf(": at %.12s the check looks at the merge only", head))
	var since int64
	tx.Q1(`SELECT coalesce(max(id),0) FROM ao.history WHERE card_id=$1`, []any{c.ID}, &since)
	tx.X(`UPDATE ao.cards SET merge_only=$2 WHERE id=$1`, c.ID, mustJSON(contract.MergeOnly{Placement: c.Placement, Head: head, Since: since, Steps: merged}))
}

func orNothing(hand string) string {
	if strings.TrimSpace(hand) == "" {
		return "nothing: git merged main by itself"
	}
	return hand
}

package broker

// A verdict that brings the card to the owner's gate carries the decision the owner takes there, and a question with options carries the same form (pkg/decision). Presence is checked
// here and not in the tools' schemas, so the agent reads which part is missing in our words.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/decision"
	"agent_orchestrator/pkg/graph"
)

func (lr *liveRun) checkDecision(ctx context.Context, r typedResult) error {
	var raw []byte
	var node string
	err := lr.b.Pool.QueryRow(ctx, `SELECT w.graph, coalesce(r.node_id,'') FROM ao.runs r JOIN ao.workflow_versions w ON w.id=r.workflow_version_id WHERE r.id=$1`, lr.grant.RunID).Scan(&raw, &node)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return fmt.Errorf("the result could not be checked, so it was not recorded: %v", err)
	}
	g, err := graph.Parse(raw)
	if err != nil {
		return fmt.Errorf("the result could not be checked, so it was not recorded: %v", err)
	}
	if _, owed := g.OwnerGateAfter(node, r.Verdict); !owed {
		return nil
	}
	var d decision.Decision
	if r.Decision != nil {
		d = *r.Decision
	}
	if missing := d.Missing(true); len(missing) > 0 {
		return fmt.Errorf("the verdict %q brings this card to the owner's gate, so submit_result needs decision, what the owner decides there. Missing: %s. The whole form: %s. Submit again with it",
			r.Verdict, strings.Join(missing, ", "), decision.Format(true))
	}
	return nil
}

type askedOption decision.Option

// UnmarshalJSON refuses the older plain words with a sentence that says what to send instead.
func (o *askedOption) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		return fmt.Errorf("an option is not a plain word (%q) any more: send the whole form: %s", s, decision.Format(false))
	}
	return json.Unmarshal(b, (*decision.Option)(o))
}

// asked puts a question of ask_owner or file_decision into the one form and returns it as the options column holds it. An open question without options still says why.
func asked(what, why string, options []askedOption, recommended, reason string) (json.RawMessage, error) {
	d := decision.Decision{What: what, Why: why, Recommended: decision.Line(recommended), Reason: reason}
	for _, o := range options {
		d.Options = append(d.Options, decision.Option(o))
	}
	var missing []string
	if len(options) > 0 {
		missing = d.Missing(false)
	} else if strings.TrimSpace(why) == "" {
		missing = []string{"why"}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the owner cannot decide on this yet, nothing was asked. Missing: %s. The whole form: %s (an open question needs only the question and why)", strings.Join(missing, ", "), decision.Format(false))
	}
	return json.Marshal(d)
}

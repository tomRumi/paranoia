package broker

import (
	"strings"
	"testing"
)

// PAR-56: on a card without the tester the code check grades the criteria; the engineer and the proposal step still cannot.
func TestWithoutTheTesterOnlyTheCodeCheckGrades(t *testing.T) {
	for _, x := range []struct {
		agent, node, verdict string
		grade                bool
		refused              string
	}{
		{"reviewer", "n10", "approve", false, "grade every criterion"},
		{"reviewer", "n10", "approve", true, ""},
		{"engineer", "n8", "done", true, "read-only for engineer"},
		{"reviewer", "n7", "approve", true, "judges a proposal"},
	} {
		w := newWorld(t, opts{mode: "ro"})
		// the shipped software workflow with its tester (n13) decided per card, this run at x.node of it, and a card that leaves the tester out
		if _, err := w.pool.Exec(ctxB, `WITH v AS (INSERT INTO ao.workflow_versions(workflow_id, version, graph, graph_sha256, note, created_by)
			SELECT v.workflow_id, v.version+1, jsonb_set(v.graph, '{nodes}', (SELECT jsonb_agg(CASE WHEN n->>'id'='n13' THEN jsonb_set(n,'{cfg,runs}','"per_card"') ELSE n END ORDER BY i)
				FROM jsonb_array_elements(v.graph->'nodes') WITH ORDINALITY e(n,i))), 'per card', 'per card', v.created_by
			FROM ao.workflow_versions v JOIN ao.workflows wf ON wf.id=v.workflow_id WHERE wf.slug='software' ORDER BY v.version DESC LIMIT 1 RETURNING id)
			UPDATE ao.runs SET workflow_version_id=(SELECT id FROM v), node_id=$3, agent_id=a.id, agent_version_id=a.current_version_id FROM ao.agents a WHERE a.name=$2 AND ao.runs.id=$1`,
			w.runID, x.agent, x.node); err != nil {
			t.Fatal(err)
		}
		if _, err := w.pool.Exec(ctxB, `UPDATE ao.cards SET step_choice='{"off":["n13"],"reason":"small"}' WHERE id=(SELECT card_id FROM ao.runs WHERE id=$1)`, w.runID); err != nil {
			t.Fatal(err)
		}
		setCriteria(w, "the page works")
		w.serve()
		args := map[string]any{"verdict": x.verdict, "summary": "looked", "ruled_out": []string{"menu"}}
		if x.grade {
			args["criteria"] = okA1
		}
		res, err := callTool(t, w.session("factory"), "submit_result", args)
		if err != nil {
			t.Fatal(err)
		}
		if out := textOf(res); res.IsError != (x.refused != "") || !strings.Contains(out, x.refused) {
			t.Errorf("%s at %s, graded %v: want refusal %q, got %v %q", x.agent, x.node, x.grade, x.refused, res.IsError, out)
		}
		passed := w.q(`(SELECT coalesce(passed,false)::text FROM ao.card_criteria WHERE card=(SELECT card_id FROM ao.runs WHERE id=$1) AND id='A1')`, w.runID)
		if want := x.grade && x.refused == ""; (passed == "true") != want {
			t.Errorf("%s at %s, graded %v: the row says passed=%s", x.agent, x.node, x.grade, passed)
		}
	}
}

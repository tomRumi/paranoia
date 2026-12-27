package runs_test

import (
	"testing"

	"agent_orchestrator/pkg/store"
)

// A block on a missing program wakes no run of its own (its alert does), and is no dead end: blocked twice at one step on it does not stop the project.
func TestAMissingProgramBlockWakesNoRunAndStopsNoProject(t *testing.T) {
	for name, lacks := range map[string]bool{"a missing program": true, "another reason": false} {
		w := newWoken(t)
		c := w.card("demo", name)
		w.order(c)
		w.at(c, "n2", "blocked", "build", "build")
		why, fix := "The database was gone", ""
		if lacks {
			why, fix = store.MissingProgramBlock+"pytest, which the agent needs: not installed", `{"href":"/projects/demo/environment/image#image-advanced","label":"x"}`
		}
		w.exec(`UPDATE ao.cards SET blocked_tag='INFRA', blocked_fix=nullif($2,'')::jsonb WHERE id=$1`, c, fix)
		w.tickRuns(w.x) // the project's row: what blocks from here on counts
		w.exec(`UPDATE ao.project_runs SET since=now() - interval '1 minute'`)
		for range 2 {
			w.exec(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary,after) SELECT created_by,'card','card.blocked',project_id,id,$2,'{"node":"n2","tag":"INFRA"}' FROM ao.cards WHERE id=$1`, c, why)
		}
		w.tickTurns()
		woke := w.count(`SELECT count(*) FROM ao.deputy_wakes WHERE card_id=$1`, c)
		stopped := w.count(`SELECT count(*) FROM ao.project_runs WHERE stopped<>''`)
		if lacks && (w.turns != 0 || woke != 0 || stopped != 0) {
			t.Errorf("%s: turns %d, wakes %d, stopped %d", name, w.turns, woke, stopped)
		}
		if !lacks && stopped != 1 {
			t.Errorf("%s: the second block at the step did not stop the project", name)
		}
	}
}

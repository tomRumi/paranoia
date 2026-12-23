package render_test

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/store"
)

// The duty to hand in a decision is in ready.md and delta.md at exactly the steps that owe it, and what the owner answered is in both, uncut.
func TestTheDecisionDutyIsStatedAtExactlyTheStepsThatOweIt(t *testing.T) {
	ctx, pool := resumedCard(t, "du", 309)
	var run, card int64
	pool.QueryRow(ctx, `SELECT id, card_id FROM ao.runs WHERE run_key='du-now'`).Scan(&run, &card)
	pool.Exec(ctx, `UPDATE ao.runs SET workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1),
		run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=$2)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$2)||':z' WHERE id=$1`, run, card)
	var key string
	pool.QueryRow(ctx, `SELECT run_key FROM ao.runs WHERE id=$1`, run).Scan(&key)
	addHistory(t, ctx, pool, key, "comment", "card.comment", "A-COMMENT", "1 hour")
	long := "the owner's words " + strings.Repeat("go on and on; ", 60) + "THE-END"
	if _, err := pool.Exec(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,body,status,answer,resolved_at)
		SELECT 'q-du','question',$1,id,'Which colour?','Which colour?','resolved',$2,now() FROM ao.actors LIMIT 1`, card, long); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `WITH a AS (INSERT INTO ao.actors(kind,name) VALUES ('user','boss-of-du') RETURNING id) INSERT INTO ao.users(id,login,display_name,role,password_hash) SELECT id,'boss-of-du','boss','owner','x' FROM a`); err != nil {
		t.Fatal(err)
	}
	owes := map[string]string{"n3": "Refinement gate", "n6": "", "n7": "Approve proposal", "n8": "", "n10": "Build gate", "n11": "Build gate", "n13": "Publish gate", "n20": ""}
	for node, gate := range owes {
		pool.Exec(ctx, `UPDATE ao.runs SET node_id=$2 WHERE id=$1`, run, node)
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: key, Verb: "deliver"})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"inbox/ready.md", "inbox/delta.md"} {
			s := string(files[name])
			has := strings.Contains(s, "\n"+render.DecisionHeading)
			if has != (gate != "") || (has && !strings.Contains(s, `owner's gate "`+gate+`"`)) {
				t.Errorf("%s %s: duty stated %v, want the gate %q:\n%s", node, name, has, gate, s)
			}
		}
		for _, name := range []string{"inbox/ready.md", "inbox/delta.md"} { // every step, not only one that owes a decision: any step may call ask_owner
			if want := `The owner's login name is "` + store.OwnerName(ctx, pool) + `"`; !strings.Contains(string(files[name]), want) {
				t.Errorf("%s %s lacks %q", node, name, want)
			}
		}
		for _, name := range []string{"inbox/history.md", "inbox/delta.md"} {
			if !strings.Contains(string(files[name]), "THE-END") {
				t.Errorf("%s %s lacks the whole answer", node, name)
			}
		}
	}
}

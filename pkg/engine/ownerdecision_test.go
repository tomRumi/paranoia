package engine_test

// One test per kind of question to the owner: an option that is not the recommended one is picked, and the next run reads the label and the note uncut.

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/store/dbtest"
)

const offered = `{"what":"Ship it?","why":"The work is ready","options":[{"label":"Ship it","consequence":"goes live","pros":"p","cons":"c","cost_risk":"low","undo":"yes","leads_to":"go_on"},{"label":"Ship, then tidy","consequence":"a follow-up card","pros":"p","cons":"c","cost_risk":"low","undo":"yes","leads_to":"go_on"},{"label":"Rework","consequence":"back to build","pros":"p","cons":"c","cost_risk":"low","undo":"yes","leads_to":"send_back"}],"recommended":"Ship it","reason":"it is done"}`

var longNote = "first line of the note\n" + strings.Repeat("and every word of it matters; ", 40) + "THE-END"

// lastRunReads is history.md of the card's newest run, as that run would be given it.
func lastRunReads(t *testing.T, r *rig, card int64) string {
	t.Helper()
	var key, uid string
	if err := r.pool.QueryRow(r.ctx, `SELECT r.run_key, c.uid::text FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE c.id=$1 ORDER BY r.id DESC LIMIT 1`, card).Scan(&key, &uid); err != nil {
		t.Fatal(err)
	}
	dbtest.RecordPlan(t, r.ctx, r.pool, key)
	files, err := (&render.Renderer{Pool: r.pool}).Render(r.ctx, contract.WakeSpec{RunKey: key, CardUID: uid})
	if err != nil {
		t.Fatal(err)
	}
	return string(files["inbox/history.md"])
}

func reads(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		// the answer is quoted as data, so every line of it starts with "> "
		if !strings.Contains(got, strings.ReplaceAll(w, "\n", "\n> ")) {
			t.Errorf("the next run does not read %q:\n%s", w, got)
		}
	}
}

// gateWorld: every run of the card hands in the decision `offered`; the card waits at the gate after its first.
func gateWorld(t *testing.T) (*rig, int64) {
	t.Helper()
	r := newRig(t, engine.Config{})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass","decision":` + offered + `}`}
	}
	id := r.card("demo", "gate choice")
	if err := r.move(id, "build"); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='approval' AND status='open' AND options->>'recommended'='Ship it'`, id); n != 1 {
		t.Fatal("the gate's request does not carry the run's decision")
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items i JOIN ao.runs x ON x.id=i.run_id AND x.agent_id=i.from_actor JOIN ao.actors a ON a.id=i.from_actor WHERE i.card_id=$1 AND i.status='open' AND a.kind='agent'`, id); n != 1 {
		t.Fatal("the gate's request is not from the agent whose run handed the decision in")
	}
	return r, id
}

func TestAnOptionPickedAtAGateReachesTheNextRun(t *testing.T) {
	r, id := gateWorld(t)
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	c := r.gate(id)
	c.Kind, c.Option = "send_back", "Ship, then tidy"
	if _, err := r.cmd(c); err == nil || err.(contract.Refusal).Code != 400 {
		t.Fatalf("an option that goes on was taken as a send back: %v", err)
	}
	c.Kind, c.Option, c.ID = "approve", "Ship, then tidy", ""
	c.Reason = longNote
	if _, err := r.cmd(c); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "running", 10*time.Second)
	reads(t, lastRunReads(t, r, id), "Chose: Ship, then tidy\nNote: first line", "THE-END")
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND chosen='approve' AND options->'options'->1->>'label'='Ship, then tidy'`, id); n != 1 {
		t.Fatal("the gate's Decision does not keep what was offered")
	}
}

func TestOwnWordsAtAGateSendTheWorkBack(t *testing.T) {
	r, id := gateWorld(t)
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	c := r.gate(id)
	c.Kind, c.Reason = "send_back", "none of these: "+longNote
	if _, err := r.cmd(c); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "running", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='gate.approved'`, id); n != 0 {
		t.Fatal("own words passed the gate")
	}
	reads(t, lastRunReads(t, r, id), "none of these: first line", "THE-END")
}

func TestAnOptionPickedOnAQuestionReachesTheNextRun(t *testing.T) {
	dbtest.Parallel(t)
	for name, say := range map[string][2]string{"option": {"blue", "blue\nNote: " + longNote}, "words": {"", "green, not those: " + longNote}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, engine.Config{})
			var mu sync.Mutex
			asked := false
			r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
				mu.Lock()
				defer mu.Unlock()
				if asked {
					return fakes.Behaviour{After: time.Hour}
				}
				asked = true
				r.pool.Exec(r.ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body, options)
					SELECT 'ask:'||r.run_key, 'question', r.card_id, r.id, r.agent_id, 'Which colour?', 'Which colour?', '{"what":"Which colour?","why":"the sign","options":[{"label":"red"},{"label":"blue"}],"recommended":"red","reason":"seen"}' FROM ao.runs r WHERE r.run_key=$1`, s.RunKey)
				return fakes.Behaviour{After: 50 * time.Millisecond}
			}
			id := r.card("demo", "asks")
			r.move(id, "build")
			r.waitState(id, "waiting_owner", 10*time.Second)
			item := int64(r.count(`SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='question' AND status='open'`, id))
			cmd := contract.Command{Kind: "answer", Card: id, Item: item, Option: say[0], Reason: longNote}
			if say[0] == "" {
				cmd.Reason = say[1]
			}
			if _, err := r.cmd(cmd); err != nil {
				t.Fatal(err)
			}
			r.waitState(id, "running", 10*time.Second)
			reads(t, lastRunReads(t, r, id), say[1][:20], "THE-END")
		})
	}
}

func TestAnOptionPickedOnADecisionReachesTheNextRun(t *testing.T) {
	dbtest.Parallel(t)
	opts := `{"what":"Which colour?","why":"the sign","options":[{"label":"red"},{"label":"blue"}],"recommended":"red","reason":"seen"}`
	for name, say := range map[string][3]string{"option": {"blue", longNote, "blue\nNote: first line"}, "words": {"", "green, not those: " + longNote, "green, not those: first line"}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, engine.Config{DecisionRecheck: time.Hour})
			id := r.card("demo", "decides")
			r.move(id, "build")
			r.waitState(id, "waiting_gate", 10*time.Second)
			dec, item := fileAgentDecision(t, r, id, "Which colour?", opts)
			if _, err := r.cmd(contract.Command{Kind: "decide", Card: id, Item: item, Option: say[0], Reason: say[1]}); err != nil {
				t.Fatal(err)
			}
			if n := r.count(`SELECT count(*) FROM ao.decisions WHERE id=$1 AND status='decided'`, dec); n != 1 {
				t.Fatal("not decided")
			}
			reads(t, lastRunReads(t, r, id), say[2], "THE-END")
		})
	}
}

func TestAFactoryQuestionTakesAnOptionWithANote(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET review_rounds=1 WHERE slug='demo'`)
	id := r.card("demo", "rounds")
	r.move(id, "build")
	for i := 0; i < 2; i++ {
		r.waitState(id, "waiting_gate", 10*time.Second)
		c := r.gate(id)
		c.Kind, c.Reason = "send_back", fmt.Sprintf("no %d", i)
		if _, err := r.cmd(c); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	r.waitState(id, "blocked", 10*time.Second)
	item := int64(r.count(`SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open'`, id))
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: id, Item: item, Option: "something else", Reason: "words"}); err == nil || err.(contract.Refusal).Code != 400 {
		t.Fatalf("a factory question took words for its option: %v", err)
	}
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: id, Item: item, Option: "continue", Reason: longNote}); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "running", 10*time.Second)
	reads(t, lastRunReads(t, r, id), "continue\nNote: first line", "THE-END")
}

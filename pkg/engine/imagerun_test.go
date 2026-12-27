package engine_test

import (
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// A card blocked because its image lacks a program runs again once the project's image changes: once per image, whoever changed it. A card a person stopped, a card blocked for
// another reason and a card with a Decision waiting are left alone.
func TestACardThatLackedAProgramRunsAgainOncePerImage(t *testing.T) {
	r := newRig(t, engine.Config{JanitorEvery: 100 * time.Millisecond})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"could_not_finish","summary":"s","cause":"infra","needs":"pytest is not installed","missing":["pytest"]}`}
	}
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := r.pool.Exec(r.ctx, sql, a...); err != nil {
			t.Fatal(err)
		}
	}
	image := func(c string) {
		x(`UPDATE ao.env_versions SET image_digest='sha256:'||repeat($1,64), image_ref=split_part(image_ref,'@',1)||'@sha256:'||repeat($1,64)`, c)
	}
	x(`UPDATE ao.projects SET wip_limit=10 WHERE slug='demo'`)
	image("a")
	runs := func(id int64) int { return r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, id) }
	reruns := func(id int64) int {
		return r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='card.rerun' AND after ? 'image' AND summary LIKE '%the project''s image changed%'`, id)
	}
	blocked := func(title string) int64 {
		id := r.card("demo", title)
		r.move(id, "build")
		r.waitState(id, "blocked", 15*time.Second)
		return id
	}
	lacking, stopped, decided, other := blocked("lacking"), blocked("stopped"), blocked("decided"), blocked("other")
	// stopped by a person: a cancel since the block, as the card page's button writes it
	x(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) SELECT $2,'run','run.cancelled',project_id,id,'run cancelled' FROM ao.cards WHERE id=$1`, stopped, r.user)
	x(`INSERT INTO ao.decisions(card_id,project_id,title,status,raised_by) SELECT id,project_id,'which one','waiting',$2 FROM ao.cards WHERE id=$1`, decided, r.user)
	x(`UPDATE ao.cards SET blocked_fix=NULL WHERE id=$1`, other)

	time.Sleep(600 * time.Millisecond)
	for _, id := range []int64{lacking, stopped, decided, other} {
		if runs(id) != 1 || reruns(id) != 0 {
			t.Fatalf("card %d ran again on the same image: %d runs", id, runs(id))
		}
	}
	image("b")
	r.waitFor("the lacking card to run on the new image and block again", 15*time.Second, func() bool { return runs(lacking) == 2 && r.view(lacking).State == "blocked" })
	time.Sleep(600 * time.Millisecond)
	if runs(lacking) != 2 || reruns(lacking) != 1 {
		t.Fatalf("once per image: %d runs, %d re-runs", runs(lacking), reruns(lacking))
	}
	for name, id := range map[string]int64{"owner-stopped": stopped, "waiting Decision": decided, "other reason": other} {
		if runs(id) != 1 || reruns(id) != 0 {
			t.Errorf("the %s card ran again", name)
		}
	}
	image("a") // an image a run has lacked the program on is not tried again
	time.Sleep(600 * time.Millisecond)
	if runs(lacking) != 2 {
		t.Fatalf("an image that was tried was tried again: %d runs", runs(lacking))
	}
	// the history of a re-run alone holds an image too, whatever its run ended with
	image("c")
	r.waitFor("a run on the third image", 15*time.Second, func() bool { return runs(lacking) == 3 && r.view(lacking).State == "blocked" })
	x(`UPDATE ao.runs SET reason='the run ended otherwise' WHERE card_id=$1 AND image_digest='sha256:'||repeat('b',64)`, lacking)
	image("b")
	time.Sleep(600 * time.Millisecond)
	if runs(lacking) != 3 {
		t.Fatalf("an image the card was re-run on was tried again: %d runs", runs(lacking))
	}
	if d := r.view(lacking).Detail; !strings.Contains(d, "pytest") {
		t.Fatalf("the block names the program: %q", d)
	}
}

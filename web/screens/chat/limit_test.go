package chat

import (
	"context"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
	dom "agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/seed/seedtest"
	schsvc "agent_orchestrator/pkg/service/schedules"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
)

// The card's check block and the task's line on Settings say that they wait for the model's limit and until when; the print the open card polls changes when a hold begins and ends.
func TestAWaitForTheModelsLimitIsOnTheCardAndOnTheTasksLine(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	seedtest.Owner(t, pool)
	exec := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// a project with an environment, a done card of it with a queued check the owner asked for, and one task due now
	exec(`INSERT INTO ao.cards(project_id,no,title,stage_key,state,placement_seq,done_at,created_by) SELECT p.id,42,'Done','done','done',2,now(),(SELECT id FROM ao.actors WHERE name='system')
		FROM ao.projects p WHERE p.slug='demo'`)
	exec(`INSERT INTO ao.deputy_checks(card_id,placement,attempt,started_by) SELECT id,2,1,(SELECT id FROM ao.actors WHERE name='deputy-owner') FROM ao.cards WHERE no=42`)
	var key string
	if err := pool.QueryRow(ctx, `SELECT p.prefix||'-42' FROM ao.projects p WHERE p.slug='demo'`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	c := &C{Env: core.Env{DB: pool}, Deps: Deps{Checks: &deputy.Checks{DB: pool}, Schedules: &schsvc.Service{UoW: store.SchedulesUnit{DB: pool}}}, tpl: Templates()}
	owner := contract.ActorID(dbtest.User(t, ctx, pool, "boss", "owner", "x"))
	if _, err := c.Schedules.Create(ctx, owner, dom.Input{Name: "Updates", Prompt: "Do the task.", Spec: "daily at 06:30", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE ao.schedules SET next_run_at=now()-interval '1 minute'`)
	look := func() (card, line, print string) {
		t.Helper()
		vm, err := c.checkVM(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if print, err = c.checkPrint(ctx, key); err != nil {
			t.Fatal(err)
		}
		return string(c.render("check", vm)), string(c.render("settings", SettingVM{CanEdit: true, Schedules: c.schedulesVM(ctx, true)})), print
	}
	card, line, free := look()
	if strings.Contains(card, "model") || strings.Contains(line, "Waits for the model") {
		t.Fatalf("with no hold:\n%s\n%s", card, line)
	}
	until := time.Now().Add(time.Hour)
	if _, err := pool.Exec(ctx, `UPDATE ao.providers SET hold_since=now(), hold_until=$1, hold_timed=true, hold_kind='session limit', hold_seen=now()`, until); err != nil {
		t.Fatal(err)
	}
	card, line, held := look()
	for what, page := range map[string]string{"the card": card, "the task's line": line} {
		if !strings.Contains(page, "Waits for the model&#39;s limit. ") || !strings.Contains(page, "the session limit is reached, goes on at") || strings.Contains(page, "slot is free") {
			t.Errorf("%s while held:\n%s", what, page)
		}
	}
	if !strings.Contains(card, `id="check-queued"`) || strings.Contains(line, ">failed<") || held == free {
		t.Errorf("held: print %s and %s\n%s\n%s", free, held, card, line)
	}
	exec(`UPDATE ao.providers SET hold_since=NULL, hold_until=NULL, hold_timed=false, hold_kind=NULL, hold_seen=NULL`)
	if card, _, after := look(); after != free || strings.Contains(card, "model") {
		t.Errorf("after the hold: print %s, was %s\n%s", after, free, card)
	}
	// no end time: the task says when it is tried again
	exec(`UPDATE ao.schedules SET last_status='interrupted', limit_runs=1, next_run_at=now()+interval '5 minutes' WHERE enabled`)
	if _, line, _ := look(); !strings.Contains(line, "Waits for the model: tried again at ") || !strings.Contains(line, ">waiting<") {
		t.Errorf("after an overload:\n%s", line)
	}
}

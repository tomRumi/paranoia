package deputy_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/deputy/actions"
	"agent_orchestrator/pkg/ready"
	envsvc "agent_orchestrator/pkg/service/environment"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The policy and the real grant give the deputy-owner's run the same tool servers: both read the card-less run of the deputy-owner in the system project through one store read
// (store.PlanInputs), one by the run row the chat runner wrote (what the broker's grant composes, ready.Plan), the other by the service method behind the policy. Every server of the
// grant is kept by the policy; the only server the policy keeps beyond it is the slot answers' (its margin: a step of the system workflow may ask for any slot) and what PolicyOf keeps
// by the row (a seeded server, an agent's own).
func TestThePolicyAndTheGrantGiveTheDeputysRunTheSameServers(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// written by a person: a row with no writer reads as the install's (Seeded), which PolicyOf keeps by its row and never asks the plan about
	var person int64
	if err := f.pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE kind<>'system' ORDER BY id LIMIT 1`).Scan(&person); err != nil {
		t.Fatal(err)
	}
	x(`INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy,all_runs,written_by) VALUES ('rc_ticked','http','http://127.0.0.1:8324/mcp','gateway_allowlist',false,$1), ('rc_slot','http','http://127.0.0.1:8325/mcp','gateway_allowlist',false,$1),
		('rc_every','http','http://127.0.0.1:8326/mcp','gateway_allowlist',true,$1), ('rc_plain','http','http://127.0.0.1:8329/mcp','gateway_allowlist',false,$1)`, person)
	x(`INSERT INTO ao.mcp_servers(name,transport,command,ro_strategy,all_runs,written_by) VALUES ('rc_every_stdio','stdio','{x}','gateway_allowlist',true,$1)`, person)
	x(`INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy,agent_id,written_by) SELECT 'rc_own','http','http://127.0.0.1:8327/mcp','gateway_allowlist',id,$1 FROM ao.agents WHERE name='deputy-owner'`, person)
	x(`INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy,agent_id,written_by) SELECT 'rc_theirs','http','http://127.0.0.1:8328/mcp','gateway_allowlist',id,$1 FROM ao.agents WHERE name='engineer'`, person)
	x(`UPDATE ao.env_versions SET mcp_server_ids=ARRAY[(SELECT id FROM ao.mcp_servers WHERE name='rc_ticked')]
		WHERE id=(SELECT e.current_version_id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.kind='system')`)
	dbtest.Slots(t, ctx, f.pool, "ao", `jsonb_build_object('target',(SELECT id FROM ao.mcp_servers WHERE name='rc_slot'))`)

	// the real path: the chat runner writes the deputy-owner's run row, the grant composes its plan from it
	run, started, err := f.checks.R.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:reach:1", Agent: "deputy-owner", Mode: "ro"})
	if err != nil || !started {
		t.Fatalf("the deputy-owner's chat run: %v %v", started, err)
	}
	plan, err := ready.Plan(ctx, f.pool, run)
	if err != nil {
		t.Fatal(err)
	}
	granted := map[int64]bool{}
	for _, u := range plan.Tools {
		granted[u.ID] = true
	}

	// the policy's path: the services over the same database
	uow := store.UnitOfWork{DB: f.pool}
	tools := &svc.ToolServers{UoW: uow}
	envs := &envsvc.Service{UoW: uow, ToolServers: tools}
	policy := actions.PolicyOf(actions.Services{Environments: envs, ToolServers: tools})
	all, err := tools.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		if strings.HasPrefix(s.Name, "rc_") && s.Seeded {
			t.Fatalf("%s reads as seeded, so the policy would keep it by its row and the plan would not be asked", s.Name)
		}
	}
	// the service behind the policy gives the same set as the grant, exactly (the policy adds its margin to it, below)
	tl, err := envs.CardLessTools(ctx, "", "deputy-owner")
	if err != nil {
		t.Fatal(err)
	}
	asked := map[int64]bool{}
	for _, u := range tl {
		asked[u.ID] = true
	}
	if !reflect.DeepEqual(asked, granted) {
		t.Errorf("the service says the deputy-owner's run is given %v, the grant gives %v", asked, granted)
	}
	slot := map[string]bool{"rc_slot": true} // the margin: the answers of the system environment's slots
	for _, s := range all {
		kept := false
		err := policy(ctx, actions.Target{Kind: actions.KindToolServer, Name: s.Name})
		var ref contract.Refusal
		if errors.As(err, &ref) && ref.Code == 403 {
			kept = true
		} else if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		byRow := s.Seeded || s.OwnerAgent != "" // kept by PolicyOf from the row, not by the plan (no rc_ server is seeded: checked above)
		switch {
		case granted[s.ID] && !kept:
			t.Errorf("the grant gives the deputy-owner's run %s and the policy does not keep it", s.Name)
		case kept && !granted[s.ID] && !slot[s.Name] && !byRow:
			t.Errorf("the policy keeps %s, which the grant does not give", s.Name)
		}
	}
	for _, name := range []string{"rc_ticked", "rc_every", "rc_own"} {
		var id int64
		f.pool.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name=$1`, name).Scan(&id)
		if !granted[id] {
			t.Errorf("the grant does not give the deputy-owner's run %s", name)
		}
	}
	for _, name := range []string{"rc_slot", "rc_theirs", "rc_plain", "rc_every_stdio"} {
		var id int64
		f.pool.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name=$1`, name).Scan(&id)
		if granted[id] {
			t.Errorf("the grant gives the deputy-owner's run %s", name)
		}
	}
}

// Slice 10: a run of the researcher cannot use a deputy-owner tool, not even the new research tool (a researcher that could ask another researcher would be a loop with the open web in it):
// the one rule of who may (deputy.CallerOf) names the run and refuses, and every tool of the server answers refused.
func TestAResearchersRunCannotUseTheDeputyOwnersTools(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	run, _, err := f.checks.R.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "research:1:1", Agent: "researcher", Mode: "ro", Message: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE ao.runs SET status='running' WHERE id=$1`, run); err != nil {
		t.Fatal(err)
	}
	if _, err := deputy.CallerOf(ctx, f.pool, run); err == nil || !strings.Contains(err.Error(), "refused") || !strings.Contains(err.Error(), "researcher") {
		t.Fatalf("CallerOf for a researcher's live run: %v", err)
	}
	for _, tool := range []string{"get_health", "list_cards", "query_db", "act", "list_actions", "comment_on_card", "research"} {
		if _, err := f.tools.Call(ctx, run, tool, `{"question":"x","card":"X-1","text":"x","sql":"select 1","action":"x"}`); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s from a researcher's run: %v, want a refusal", tool, err)
		}
	}
}

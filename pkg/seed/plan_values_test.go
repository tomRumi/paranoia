package seed

import (
	"context"
	"slices"
	"testing"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// Slice 10C: the import plan names the value of each permission switch it would write (deputy_may_*, deputy_after_research_*) and of an agent version's accept_token_exposure, so the
// owner sees what an import would switch on before confirming it. Other settings are named as before.
func TestThePlanShowsTheValuesOfThePermissionSwitches(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	files := map[string][]byte{
		"settings.json":                []byte(`{"deputy_may_setup":true,"deputy_after_research_toolservers":true,"deputy_may_agents":false,"research_wait_minutes":10}`),
		"providers/prov/provider.json": []byte(`{"wire":"openai","base_url":"https://x.test/v1","auth":"none","note":"","enabled":true,"module_config":{},"egress_hosts":[]}`),
		"providers/prov/models.json":   []byte(`[{"model":"m1","enabled":true}]`),
		"agents/scout.json": []byte(`{"role_summary":"s","move_role":"none","session_mode":"normal","archived":false,"version":{"instructions":"i","provider":"prov","model":"m1","subagent_model":null,
			"effort":"low","harness":"fake","default_env":null,"max_turns":null,"skills":[],"skill_write":false,"permissions":{},"open_web":true,"accept_token_exposure":true,"no_tool_servers":true,"browser":false,"seed":false}}`),
	}
	out, err := Plan(ctx, pool, files)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"setting deputy_may_setup = true", "setting deputy_after_research_toolservers = true", "setting deputy_may_agents = false", "setting research_wait_minutes",
		"agent scout: open_web = true, accept_token_exposure = true"} {
		if !slices.Contains(out.Added, want) {
			t.Errorf("the plan lacks %q: %q", want, out.Added)
		}
	}
	if slices.Contains(out.Added, "agent scout") || len(out.Added) != 6 {
		t.Errorf("the agent is named twice, or an entry is missing: %q", out.Added)
	}
}

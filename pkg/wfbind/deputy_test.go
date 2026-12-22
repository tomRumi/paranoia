package wfbind_test

import (
	"context"
	"strings"
	"testing"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/pkg/wfbind"
)

// Real run 4 (problem 5): the template's deputy-owner stayed on the placeholder (the test provider, harness fake) while the four agents ran on a real provider, so the Done check could only say cannot_check
// and the owner was never told. Readiness names it, with the page that fixes it. A setup where every agent is still on the placeholder is a test rig and says nothing; one where the deputy is real says nothing.
func TestADeputyOwnerOnThePlaceholderBesideRealAgentsIsAGap(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	gap := func() string {
		g, err := wfbind.DeputyGap(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	if g := gap(); g != "" {
		t.Fatalf("every agent on the placeholder is a test rig, not a gap: %q", g)
	}
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`INSERT INTO ao.providers(name,wire,base_url,auth) VALUES ('real','openai','https://api.real.example/v1','bearer')`)
	x(`INSERT INTO ao.provider_models(provider_id,model) SELECT id,'m' FROM ao.providers WHERE name='real'`)
	move := func(agent string) {
		x(`UPDATE ao.agent_versions SET provider_id=(SELECT id FROM ao.providers WHERE name='real'), model='m' WHERE id=(SELECT current_version_id FROM ao.agents WHERE name=$1)`, agent)
	}
	move("engineer")
	g := gap()
	if !strings.Contains(g, "deputy-owner") || !strings.Contains(g, "real provider") || strings.Contains(g, "fake") {
		t.Fatalf("a real engineer beside a placeholder deputy-owner: %q", g)
	}
	move("deputy-owner")
	if g := gap(); g != "" {
		t.Fatalf("the deputy-owner is on a real provider: %q", g)
	}
	// Production, 2026-11-23: a test rig's archived agents (m25-*, one with move role deputy-owner, all on the placeholder) made every project read "Not ready to run". An archived agent runs nothing.
	x(`WITH a AS (INSERT INTO ao.actors(kind,name) VALUES ('agent','rig-deputy-owner') RETURNING id) INSERT INTO ao.agents(id,name,move_role,current_version_id,archived_at)
		SELECT a.id,'rig-deputy-owner','deputy-owner',(SELECT current_version_id FROM ao.agents WHERE name='architect'),now() FROM a`)
	if g := gap(); g != "" {
		t.Fatalf("an archived deputy-owner on the placeholder is no gap: %q", g)
	}
}

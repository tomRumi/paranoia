package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// A skill the product adds for a role reaches an installed agent with the update, once: the agent's other skills stay, and a skill the owner takes away again stays away.
func TestASkillTheProductAddsReachesAnInstalledAgentOnce(t *testing.T) {
	ctx := context.Background()
	for name, before := range map[string]string{"a fresh install": "{}", "an installed one": "{paranoia-admin,mine}"} {
		t.Run(name, func(t *testing.T) {
			dsn := dbtest.New(t)
			pool, err := store.Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
				t.Fatal(err)
			}
			script, _ := filepath.Abs("../../ops/skills/skills.sh")
			t.Setenv("AO_SKILLS_DIR", t.TempDir())
			t.Setenv("AO_SKILLS_SCRIPT", script)
			t.Setenv("AO_DSN", dsn)
			const current = `id=(SELECT current_version_id FROM ao.agents WHERE name='deputy-owner')`
			skillsOfDeputy := func() (s string) {
				if err := pool.QueryRow(ctx, `SELECT array_to_string(skills,',') FROM ao.agent_versions WHERE `+current).Scan(&s); err != nil {
					t.Fatal(err)
				}
				return s
			}
			deploy := func() {
				if rc := skillsCmd(ctx, []string{"seed", "--seed-dir", "../../seed"}); rc != 0 {
					t.Fatalf("skills seed: %d", rc)
				}
			}
			if _, err := pool.Exec(ctx, `UPDATE ao.agent_versions SET skills=$1::text[] WHERE `+current, before); err != nil {
				t.Fatal(err)
			}
			deploy()
			want := "paranoia-admin,project-setup,ci-pipeline"
			if before != "{}" {
				want = "paranoia-admin,mine,project-setup,ci-pipeline"
			}
			if got := skillsOfDeputy(); got != want {
				t.Fatalf("after the update: %s, want %s", got, want)
			}
			if _, err := pool.Exec(ctx, `UPDATE ao.agent_versions SET skills='{paranoia-admin}' WHERE `+current); err != nil {
				t.Fatal(err)
			}
			deploy()
			if got := skillsOfDeputy(); strings.Contains(got, "project-setup") {
				t.Fatalf("a skill the owner took away came back: %s", got)
			}
		})
	}
}

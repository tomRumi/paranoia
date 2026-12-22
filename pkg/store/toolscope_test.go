package store_test

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// Carriers is environment.ImageCarries's rule in SQL: for every shape the tools list takes, the store and the rule agree.
func TestCarriersIsImageCarries(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	dbtest.NewProject(t, ctx, pool, "demo")
	read := store.UnitOfWork{DB: pool}.Read().ToolServers()
	for _, tools := range []string{`[]`, `["playwright"]`, `["git","playwright"]`, `["play"]`, `["playwright-x"]`, `{"playwright":true}`, `"playwright"`} {
		if _, err := pool.Exec(ctx, `UPDATE ao.env_versions SET tools=$1::jsonb WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=(SELECT id FROM ao.projects WHERE slug='demo'))`, tools); err != nil {
			t.Fatal(err)
		}
		cs, err := read.Carriers(ctx, "playwright")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, c := range cs {
			if c.Project == "demo" {
				found = true
				if want := environment.ImageCarries([]byte(tools), "playwright"); c.Carries != want {
					t.Errorf("tools %s: Carriers says %v, ImageCarries %v", tools, c.Carries, want)
				}
			}
		}
		if !found {
			t.Fatalf("demo's environment is not listed: %+v", cs)
		}
	}
}

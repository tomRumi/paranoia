package store_test

import (
	"context"
	"fmt"
	"testing"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// A project made after 0704 gets its own copy of the template it is made from, version 1 byte-equal to the template's current; the template is left as it was.
func TestGiveProjectWorkflowCopiesTheTemplatesCurrentVersion(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var actor, tpl int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','owner') RETURNING id`).Scan(&actor)
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('t','T','template') RETURNING id`).Scan(&tpl)
	for v := 1; v <= 2; v++ {
		if _, err := pool.Exec(ctx, `WITH v AS (INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,created_by) VALUES ($1,$2::int,$3,'sha'||($2::int)::text,$4) RETURNING id) UPDATE ao.workflows SET current_version_id=v.id FROM v WHERE ao.workflows.id=$1`,
			tpl, v, fmt.Sprintf(`{"v": %d, "a":  [1, 2]}`, v), actor); err != nil {
			t.Fatal(err)
		}
	}
	p := dbtest.Project(t, ctx, pool, "t", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, tpl)
	var slug, note string
	var same bool
	var ver int
	if err := pool.QueryRow(ctx, `SELECT w.slug, v.version, v.note, v.graph::text = t.graph::text AND v.graph_sha256 = t.graph_sha256 AND v.template_version_id = t.id
		FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id AND w.project_id=p.id AND w.kind='project' JOIN ao.workflow_versions v ON v.id=w.current_version_id,
		ao.workflows tw JOIN ao.workflow_versions t ON t.id=tw.current_version_id WHERE p.id=$1 AND tw.id=$2`, p, tpl).Scan(&slug, &ver, &note, &same); err != nil {
		t.Fatal(err)
	}
	if slug != "project-p" || ver != 1 || note != "copied from template t v2" || !same {
		t.Errorf("the project's workflow is %s v%d %q, byte-equal to the template's current %v", slug, ver, note, same)
	}
}

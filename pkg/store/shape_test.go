package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// shapeWorld is a database with every migration, a template workflow w, a project demo and the system project ao, each with its own workflow and env (dbtest.Project).
func shapeWorld(t *testing.T) (*pgxpool.Pool, *store.Cards, int64) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var actor, wf int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','owner-x') RETURNING id`).Scan(&actor)
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('demo','DEMO','software',$1) RETURNING id`, wf)
	dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id,active) VALUES ('ao','AO','system',$1,false) RETURNING id`, wf)
	return pool, &store.Cards{DB: pool, Files: t.TempDir(), MaxFile: 1 << 20}, actor
}

// refusedInWords says whether err is the data's refusal (migration 0705), read through store.Words as an ErrInput whose text contains want.
func refusedInWords(err error, want string) bool {
	var in store.ErrInput
	return errors.As(store.Words(err), &in) && strings.Contains(string(in), want)
}

// The system project takes no cards and is never active (design fn-projenv Q2), kept by the data: CreateCard (the board's New card and the deputy's file_proposal), a raw
// insert and a move are each refused in words, and so is turning it on. A project is not changed into the system project while it holds cards.
func TestTheSystemProjectTakesNoCardsAndIsNeverActive(t *testing.T) {
	ctx := context.Background()
	pool, cards, actor := shapeWorld(t)
	if _, err := cards.CreateCard(ctx, store.NewCard{Project: "ao", Title: "a card for AO", By: 1}); !refusedInWords(err, "takes no cards") {
		t.Errorf("CreateCard into the system project: %v, want the refusal in words", err)
	}
	_, err := pool.Exec(ctx, `INSERT INTO ao.cards(project_id,no,title,stage_key,created_by) SELECT id,99,'raw','backlog',$1 FROM ao.projects WHERE slug='ao'`, actor)
	if !refusedInWords(err, "takes no cards") {
		t.Errorf("a raw insert into the system project: %v", err)
	}
	key, err := cards.CreateCard(ctx, store.NewCard{Project: "demo", Title: "a card", By: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `UPDATE ao.cards SET project_id=(SELECT id FROM ao.projects WHERE slug='ao') WHERE no=$1::int`, strings.TrimPrefix(key, "DEMO-"))
	if !refusedInWords(err, "takes no cards") {
		t.Errorf("moving a card into the system project: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.projects SET active=true WHERE slug='ao'`); !refusedInWords(err, "never active") {
		t.Errorf("turning the system project on: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.projects SET active=false WHERE slug='ao'; UPDATE ao.projects SET kind='system', active=false WHERE slug='demo'`); err == nil {
		t.Error("a project with cards became a second system project")
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.kind='system'`).Scan(&n)
	if n != 0 {
		t.Errorf("%d cards are in the system project", n)
	}
}

// A project that is not archived has its own env, checked at commit (fn-projenv 2): a project made without one is refused, and so is taking its env away (deleting it, or
// unowning it); the template env cannot be deleted. Each refusal is in words. A project made with its env in one transaction commits.
func TestAProjectWithoutItsEnvIsRefusedAtCommit(t *testing.T) {
	ctx := context.Background()
	pool, _, _ := shapeWorld(t)
	inTx := func(lines ...string) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		for _, q := range lines {
			if _, err := tx.Exec(ctx, q); err != nil {
				return err
			}
		}
		return tx.Commit(ctx)
	}
	bare := []string{
		`INSERT INTO ao.projects(slug,prefix,kind,workflow_id) SELECT 'bare','BARE','software',id FROM ao.workflows WHERE slug='w'`,
		`INSERT INTO ao.workflows(slug,name,kind,project_id) SELECT 'project-bare','bare','project',id FROM ao.projects WHERE slug='bare'`,
		`UPDATE ao.projects SET workflow_id=(SELECT id FROM ao.workflows WHERE slug='project-bare') WHERE slug='bare'`,
	}
	if err := inTx(bare...); !refusedInWords(err, "no environment of its own") {
		t.Errorf("a project made without its env: %v, want the refusal at commit in words", err)
	}
	withEnv := append(bare, `INSERT INTO ao.envs(name,kind,project_id) SELECT 'bare','project',id FROM ao.projects WHERE slug='bare'`)
	if err := inTx(withEnv...); err != nil {
		t.Errorf("a project made with its env in one transaction: %v", err)
	}
	if err := inTx(`UPDATE ao.envs SET kind='retired', project_id=NULL WHERE name='demo'`); !refusedInWords(err, "no environment of its own") {
		t.Errorf("unowning a project's env: %v", err)
	}
	if err := inTx(`UPDATE ao.envs SET current_version_id=NULL WHERE name='bare'`, `DELETE FROM ao.env_versions WHERE env_id=(SELECT id FROM ao.envs WHERE name='bare')`, `DELETE FROM ao.envs WHERE name='bare'`); !refusedInWords(err, "no environment of its own") {
		t.Errorf("deleting a project's env: %v", err)
	}
	if err := inTx(`UPDATE ao.envs SET kind='retired' WHERE kind='template'`); !refusedInWords(err, "template environment cannot go") {
		t.Errorf("turning the template into another kind: %v", err)
	}
	// an archived project keeps no such rule: its runs keep their versions either way
	if err := inTx(`UPDATE ao.projects SET archived_at=now() WHERE slug='bare'`, `UPDATE ao.envs SET current_version_id=NULL WHERE name='bare'`, `DELETE FROM ao.env_versions WHERE env_id=(SELECT id FROM ao.envs WHERE name='bare')`, `DELETE FROM ao.envs WHERE name='bare'`); err != nil {
		t.Errorf("removing the env of an archived project: %v", err)
	}
	var without int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.projects p WHERE p.archived_at IS NULL AND NOT EXISTS (SELECT 1 FROM ao.envs e WHERE e.project_id=p.id)`).Scan(&without)
	if without != 0 {
		t.Errorf("%d projects are without their env", without)
	}
}

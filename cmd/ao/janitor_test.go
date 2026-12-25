package main

import (
	"slices"
	"testing"

	"agent_orchestrator/pkg/launcher"
)

// F1: the trash sweep leaves a workspace alone when the last rw run in it has no record that its work was taken back. The last run counts (a take-back sends the whole branch), a run that never
// started wrote nothing, and a read-only run has nothing to take.
func TestTheSweepHoldsAWorkspaceWhoseLastRwRunWasNotTakenBack(t *testing.T) {
	ctx, pool := seeded(t, "rw", 980)
	uid := func() string {
		var u string
		pool.QueryRow(ctx, `SELECT c.uid::text FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE r.run_key='k-rw'`).Scan(&u)
		return u
	}()
	name := launcher.WorkspaceName(uid, "engineer")
	held := func() bool {
		m, err := untakenWorkspaces(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		return m[name]
	}
	if held() {
		t.Fatal("a run that never started wrote nothing: nothing to hold")
	}
	pool.Exec(ctx, `UPDATE ao.runs SET started_at=now() WHERE run_key='k-rw'`)
	if !held() {
		t.Fatal("a started rw run with no take-back recorded must hold its workspace")
	}
	pool.Exec(ctx, `UPDATE ao.runs SET status='ok', ended_at=now(), work_back_at=now() WHERE run_key='k-rw'`)
	if held() {
		t.Fatal("a run whose take-back is recorded does not hold the workspace")
	}
	// a later run of the same agent on the same card that ended without a take-back (cancelled): the workspace holds again
	if _, err := pool.Exec(ctx, `INSERT INTO ao.runs(reason, run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name, started_at)
		SELECT 'cancelled by the test', 'k-rw-2', kind, project_id, card_id, agent_id, node_id, stage_key, 2, phase, 'cancelled', mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, 'k-rw-2', now() FROM ao.runs WHERE run_key='k-rw'`); err != nil {
		t.Fatal(err)
	}
	if !held() {
		t.Fatal("the last rw run was cancelled and its work may still be in the clone: hold the workspace")
	}
	pool.Exec(ctx, `UPDATE ao.runs SET mode='ro' WHERE run_key='k-rw-2'`)
	if held() {
		t.Fatal("a read-only run is not a reason to hold the workspace")
	}
}

// F1: a take-back that cannot even find its run is an error for the engine to hear, not a silent "nothing to do".
func TestWorkBackReportsARunItCannotRead(t *testing.T) {
	_, pool := seeded(t, "rw", 981)
	f := workBack(pool, nil, &launcher.Step{}, nil)
	if err := f(t.Context(), "no-such-container"); err != nil {
		t.Fatalf("a container that is no run's is nothing to take back: %v", err)
	}
	pool.Close()
	if err := f(t.Context(), "k-rw"); err == nil {
		t.Fatal("a database that cannot answer was read as 'nothing to take back'")
	}
}

// S6.a (agreement 13: "for children until the parent is Done"): the cards whose environments end are the Done cards that are not a child of a card that is still open. A child that is Done keeps its
// workspaces until its parent is Done too; a card with no parent ends at its own Done.
func TestAChildsWorkspacesEndWithItsParentNotItsOwnDone(t *testing.T) {
	ctx, pool := seeded(t, "rw", 982)
	var childUID string
	pool.QueryRow(ctx, `SELECT c.uid::text FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE r.run_key='k-rw'`).Scan(&childUID)
	var parentUID string
	if err := pool.QueryRow(ctx, `INSERT INTO ao.cards(project_id, no, title, stage_key, state, created_by) SELECT project_id, no+1000, 'parent', stage_key, 'running', created_by FROM ao.cards WHERE uid=$1::uuid RETURNING uid::text`, childUID).Scan(&parentUID); err != nil {
		t.Fatal(err)
	}
	ended := func() []string {
		got, err := endedCards(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	pool.Exec(ctx, `UPDATE ao.cards SET state='done' WHERE uid=$1::uuid`, childUID)
	if !slices.Contains(ended(), childUID) {
		t.Fatal("a Done card with no parent ends its environments at its own Done")
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET parent_card_id=(SELECT id FROM ao.cards WHERE uid=$2::uuid), child_position=1 WHERE uid=$1::uuid`, childUID, parentUID); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(ended(), childUID) {
		t.Fatal("a Done child of an open parent lost its workspaces at its own Done: they stay until the parent is Done")
	}
	pool.Exec(ctx, `UPDATE ao.cards SET state='done' WHERE uid=$1::uuid`, parentUID)
	if got := ended(); !slices.Contains(got, childUID) || !slices.Contains(got, parentUID) {
		t.Fatalf("with the parent Done the child's workspaces end with it: %v", got)
	}
}

// PAR-135 A3, A4: merged is a Done card with a commit its publish recorded and no rw run after it. "Mark done" records none.
func TestWhichCardsAreMerged(t *testing.T) {
	ctx, pool := seeded(t, "rw", 983)
	var uid string
	pool.QueryRow(ctx, `SELECT c.uid::text FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE r.run_key='k-rw'`).Scan(&uid)
	merged := func(card string) bool {
		got, err := mergedCards(ctx, pool, card)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(got, uid)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE ao.runs SET started_at=now()-interval '2 hours' WHERE run_key='k-rw'`)
	exec(`UPDATE ao.cards SET state='done' WHERE uid='` + uid + `'`)
	if merged("") {
		t.Fatal("a Done card without a recorded merge")
	}
	exec(`INSERT INTO ao.effects(card_id, key, kind, policy, status, output, ended_at) SELECT card_id, 'p983', 'publish', 'verify_first', 'done', '{}', now()-interval '1 hour' FROM ao.runs WHERE run_key='k-rw'`)
	if merged("") {
		t.Fatal("a publish that recorded no commit")
	}
	exec(`UPDATE ao.effects SET output='{"sha":"abc"}' WHERE key='p983'`)
	if !merged("") || !merged(uid) || merged("99999999-9999-4999-8999-999999999999") {
		t.Fatal("a published Done card is merged, alone or among all")
	}
	exec(`UPDATE ao.cards SET state='running' WHERE uid='` + uid + `'`)
	if merged("") {
		t.Fatal("a card that is not Done")
	}
	exec(`UPDATE ao.cards SET state='done' WHERE uid='` + uid + `'`)
	exec(`UPDATE ao.runs SET started_at=now() WHERE run_key='k-rw'`)
	if merged("") {
		t.Fatal("work written after the publish is not merged")
	}
}

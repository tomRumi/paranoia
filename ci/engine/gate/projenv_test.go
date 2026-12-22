package gate

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// newEnvVersion saves a new version of the project's env (what the Environment tab's Save does: a copy with one change) through store.NewEnvVersion, the one insert of a
// later env version, and returns its id.
func (w *World) newEnvVersion(slug, note string) int64 {
	w.T.Helper()
	env := int64(w.Int(`SELECT e.id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.slug=$1`, slug))
	pids := w.Int(`SELECT ev.pids FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.id=$1`, env) + 1
	if _, err := store.NewEnvVersion(w.Ctx, w.Pool, env, w.Owner, store.EnvChange{Pids: &pids, Note: note}); err != nil {
		w.T.Fatal(err)
	}
	return int64(w.Int(`SELECT current_version_id FROM ao.envs WHERE id=$1`, env))
}

func (w *World) runEnv(card int64, node string) int64 {
	w.T.Helper()
	return int64(w.Int(`SELECT env_version_id FROM ao.runs WHERE card_id=$1 AND node_id=$2 ORDER BY id DESC LIMIT 1`, card, node))
}

// A run records the current version of its own project's env (design fn-projenv 4). A version saved while the card runs leaves the live run on the version it started with and
// applies from the next run the engine starts; launch and readiness read the run row only.
func TestARunTakesItsProjectsEnvAndANewVersionAppliesFromTheNextRun(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("env versions")
	w.WalkTo(id, "n3", "running")
	v1 := int64(w.Int(`SELECT e.current_version_id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.slug=$1`, Project))
	if got := w.runEnv(id, "n3"); got != v1 {
		t.Fatalf("the run of n3 recorded env version %d, the project's current is %d", got, v1)
	}
	v2 := w.newEnvVersion(Project, "saved while n3 runs")
	w.Settle()
	if got := w.runEnv(id, "n3"); got != v1 {
		t.Fatalf("a version saved mid-run changed the live run's env version to %d (want %d)", got, v1)
	}
	w.WalkTo(id, "n6", "running")
	if got := w.runEnv(id, "n6"); got != v2 {
		t.Fatalf("the next run (n6) recorded env version %d, want the new current %d", got, v2)
	}
	if got := w.runEnv(id, "n3"); got != v1 {
		t.Fatalf("the finished run of n3 now names env version %d, want %d", got, v1)
	}
	w.RequireHealthy("after a new env version mid-card")
}

// A project whose env is gone (retired, or never made) blocks the card at its next run with INFRA and words, instead of starting a run on some other env.
func TestARunWithoutAProjectEnvBlocksWithInfra(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("env gone")
	w.WalkTo(id, "n3", "running")
	dbtest.UnownEnvs(t, w.Ctx, w.Pool, "p.slug='"+Project+"'") // a state the data refuses (0705); the engine's INFRA block stays the defence
	if !w.FinishGolden(id) {
		t.Fatal("no live run at n3")
	}
	for i := 0; i < 10 && w.View(id).State != "blocked"; i++ {
		w.Settle()
		if v := w.View(id); v.State == "waiting_gate" {
			if err := w.ApproveGate(id); err != nil {
				t.Fatal(err)
			}
		}
	}
	v := w.View(id)
	if v.State != "blocked" || v.Tag != "INFRA" || !strings.Contains(v.Detail, "no environment") {
		t.Fatalf("the next run without a project env: %s (want blocked INFRA, no environment)", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND node_id='n6'`, id); n != 0 {
		t.Fatalf("%d runs started at n6 without a project env", n)
	}
	w.RequireHealthy("blocked for want of an env")
}

package provision_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/provision"
)

// PAR-230 A1, A5: a delete moves the project's git copy aside, so a new project of the same name starts without the old branches; when the copy cannot be moved the delete stops in
// words with the project archived, and the same delete finishes later. It moves the copy also when an earlier try recorded the step ok.
func TestDeleteMovesTheGitCopyAsideOrStops(t *testing.T) {
	ctx, pool, by := seeded(t)
	script, _ := filepath.Abs("../../ops/git/gitsync.sh")
	git := &gitsync.Store{Script: script, Dir: t.TempDir(), Image: "unused"}
	branches := func() string {
		repo, _ := git.Repo("demo")
		out, _ := exec.Command("git", "--git-dir="+repo, "for-each-ref", "--format=%(refname)").Output()
		return string(out)
	}
	makeCopy := func() {
		t.Helper()
		if err := git.Init(ctx, "demo", t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	makeCopy()
	repo, _ := git.Repo("demo")
	if out, err := exec.Command("git", "--git-dir="+repo, "update-ref", "refs/heads/card/OLD-1", "refs/heads/main").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	// a file where the folder of moved copies belongs: the move cannot be made
	block := filepath.Join(git.Dir, ".gone")
	if err := os.WriteFile(block, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := provision.Delete(ctx, pool, &purger{}, git, "demo", "demo", by)
	if err == nil || !strings.Contains(err.Error(), "stopped at its git copy") {
		t.Fatalf("a copy that cannot be moved: %v", err)
	}
	var archived bool
	var status string
	pool.QueryRow(ctx, `SELECT p.archived_at IS NOT NULL, s.status FROM ao.projects p JOIN ao.project_provision s ON s.project_id=p.id AND s.step='purge_git' WHERE p.slug='demo'`).Scan(&archived, &status)
	if !archived || status != "failed" || !strings.Contains(branches(), "card/OLD-1") {
		t.Fatalf("after the failure: archived %v, step %q, branches %q", archived, status, branches())
	}
	os.Remove(block)
	// an earlier try recorded the step ok, and the copy is there again
	if _, err := pool.Exec(ctx, `UPDATE ao.project_provision SET status='ok', detail='moved aside' WHERE step='purge_git'`); err != nil {
		t.Fatal(err)
	}
	got, err := provision.Delete(ctx, pool, &purger{}, git, "demo", "demo", by)
	if err != nil {
		t.Fatal(err)
	}
	var summary string
	pool.QueryRow(ctx, `SELECT summary FROM ao.history WHERE action='project.deleted'`).Scan(&summary)
	if !strings.HasPrefix(got.Git, "moved aside") || !strings.Contains(summary, "git copy on this server: moved aside") {
		t.Errorf("said %q, history %q", got.Git, summary)
	}
	if _, err := os.Stat(repo); err == nil {
		t.Fatal("the copy is still in place")
	}
	makeCopy() // the new project of the same name
	if b := branches(); strings.Contains(b, "OLD-1") {
		t.Errorf("the new project has the old branches: %q", b)
	}
}

// PAR-230 A1: no delete while an image of the project is being built.
func TestDeleteWaitsForAnImageBuild(t *testing.T) {
	ctx, pool, by := seeded(t)
	if _, err := pool.Exec(ctx, `WITH v AS (INSERT INTO ao.project_image_versions(project_id, version, containerfile, sha, created_by) SELECT p.id, 1, 'FROM x', 'x', $1 FROM ao.projects p WHERE p.slug='demo' RETURNING id, project_id)
		INSERT INTO ao.project_image_builds(project_id, version_id, status, image_ref, minutes, memory, cpus, pids, created_by)
		SELECT project_id, id, 'running', 'localhost/ao-project-demo:1', 30, '4g', 1, 512, $1 FROM v`, by); err != nil {
		t.Fatal(err)
	}
	p := &purger{}
	if _, err := provision.Delete(ctx, pool, p, nil, "demo", "demo", by); err == nil || !strings.Contains(err.Error(), "being built") || len(p.asked) > 0 {
		t.Fatalf("during a build: %v, asked %v", err, p.asked)
	}
	pool.Exec(ctx, `UPDATE ao.project_image_builds SET status='failed', ended_at=now()`)
	if got, err := provision.Delete(ctx, pool, p, nil, "demo", "demo", by); err != nil || got.Git != "no git store on this install" {
		t.Fatalf("after the build: %q %v", got.Git, err)
	}
}

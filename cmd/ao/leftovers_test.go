package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

type noBroker struct{}

func (noBroker) PurgeStep(_ context.Context, _, step string) (string, error) {
	return step + " removed", nil
}

// PAR-230 A1, A2, A3: after a project is deleted, one clean-up takes its run folders (more than the 500 of one kind the list of a page would hold), its images, build folders and moved
// git copy, and what an earlier delete left; the stored file of its card goes to trash once older than a day. What another project owns, archived or not, stays.
func TestOneCleanUpAfterADeleteLeavesNothingOfTheProject(t *testing.T) {
	ctx, pool := seeded(t, "rw", 972)
	root := t.TempDir()
	runs, files, builds, podlog := filepath.Join(root, "runs"), filepath.Join(root, "artifacts"), filepath.Join(root, "builds"), filepath.Join(root, "podman.log")
	for _, d := range []string{runs, files, builds} {
		os.MkdirAll(d, 0o700)
	}
	var by int64
	const other = "other"
	var wfID int64
	var wf string
	if err := pool.QueryRow(ctx, `SELECT id, slug FROM ao.workflows WHERE kind='template' ORDER BY id LIMIT 1`).Scan(&wfID, &wf); err != nil {
		t.Fatal(err)
	}
	dbtest.Project(t, ctx, pool, wf, `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('other','OT','x',$1) RETURNING id`, wfID)
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&by)
	pool.Exec(ctx, `UPDATE ao.runs SET status='ok', ended_at=now()-interval '1 hour' WHERE run_key='k-rw'`)

	// the card files: one of demo alone, one that a card of another project holds too
	cards := &store.Cards{DB: pool, Files: files}
	attach := func(project, content string) {
		t.Helper()
		key, err := cards.CreateCard(ctx, store.NewCard{Project: project, Title: content, By: contract.ActorID(by)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cards.AttachDetected(ctx, key, "f.txt", "", strings.NewReader(content), contract.ActorID(by)); err != nil {
			t.Fatal(err)
		}
	}
	sum := func(content string) (s string) {
		pool.QueryRow(ctx, `SELECT a.sha256 FROM ao.artifacts a JOIN ao.evidence e ON e.artifact_id=a.id JOIN ao.cards c ON c.id=e.card_id WHERE c.title=$1 LIMIT 1`, content).Scan(&s)
		return s
	}
	attach("demo", "own")
	attach("demo", "shared")
	attach(other, "shared")
	own, shared := sum("own"), sum("shared")

	script, _ := filepath.Abs("../../ops/git/gitsync.sh")
	git := &gitsync.Store{Script: script, Dir: filepath.Join(root, "git"), Image: "unused"}
	long := time.Now().Add(-72 * time.Hour)
	for _, p := range []string{"demo.git", "view/demo.git", "left.git", other + ".git"} {
		os.MkdirAll(filepath.Join(git.Dir, p, "objects"), 0o700)
		os.Chtimes(filepath.Join(git.Dir, p), long, long)
	}

	var kept int64
	if err := pool.QueryRow(ctx, `WITH v AS (INSERT INTO ao.project_image_versions(project_id, version, containerfile, sha, created_by) SELECT id, 1, 'FROM x', 'x', $1 FROM ao.projects WHERE slug=$2 RETURNING id, project_id)
		INSERT INTO ao.project_image_builds(project_id, version_id, status, ended_at, image_ref, image_digest, minutes, memory, cpus, pids, created_by)
		SELECT project_id, id, 'ok', now(), 'localhost/ao-project-'||$2||':1', 'sha256:'||repeat('a',64), 30, '4g', 1, 512, $1 FROM v RETURNING id`, by, other).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.projects SET archived_at=now() WHERE slug=$1`, other)
	const demoBuild, leftBuild = "900001", "900002"
	keptDir := fmt.Sprint(kept)
	for _, d := range []string{demoBuild, leftBuild, keptDir, "box-images"} {
		os.MkdirAll(filepath.Join(builds, d, "work"), 0o700)
		os.Chtimes(filepath.Join(builds, d), long, long)
	}
	images := fmt.Sprintf(`[{"Names":["localhost/ao-project-demo:9"],"Created":%[1]d},{"Names":["localhost/ao-project-left:2"],"Created":%[1]d},{"Names":["localhost/ao-project-%[2]s:1"],"Created":%[1]d},{"Names":["localhost/ao-stack-go:1"],"Created":%[1]d}]`, long.Unix(), other)
	podman := filepath.Join(root, "podman")
	os.WriteFile(podman, []byte("#!/bin/sh\necho \"$*\" >>"+podlog+"\ncase $1 in\nimages) echo '"+images+"';;\nunshare) shift; \"$@\";;\nesac\n"), 0o755)
	t.Setenv("PODMAN", podman)
	t.Setenv("AO_HOLDER_IMAGE", "h@sha256:x")
	t.Setenv("AO_BUILDER_IMAGE", "b@sha256:x")

	var folders []string
	for i := range 520 {
		folders = append(folders, fmt.Sprintf("ao-card-%d", i))
	}
	folders = append(folders, "ws-99999999-9999-4999-8999-999999999999-engineer")
	for _, f := range folders {
		tree(t, runs, f+"/outbox/x")
		os.Chtimes(filepath.Join(runs, f), long, long)
	}

	if _, err := provision.Delete(ctx, pool, noBroker{}, git, "demo", "demo", by); err != nil {
		t.Fatal(err)
	}
	if present(git.Dir, "demo.git") || present(git.Dir, "view/demo.git") {
		t.Fatal("the git copies are in place after the delete")
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.artifacts SET created_at=$1`, long); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{own, shared} {
		os.Chtimes(cards.Path(s), long, long)
	}

	c := &cleaner{pool: pool, w: &launcher.Walls{Step: launcher.Step{Podman: podman, RunDir: runs, Instance: "t"}}, runDir: runs, git: git, files: files, builds: builds,
		disk: func(string) (uint64, uint64, error) { return 1, 100, nil }} // not the box's own disk: how full it is is no part of this test
	lines, rc := c.all(ctx, time.Minute, false)
	if rc != 0 {
		t.Fatalf("the clean-up failed: %v", lines)
	}
	day := "trash/" + time.Now().UTC().Format("2006-01-02") + "/"
	for _, f := range folders {
		if present(runs, f) || !present(runs, day+f) {
			t.Fatalf("run folder %s is not in trash", f)
		}
	}
	for p, want := range map[string]bool{
		"builds/" + demoBuild: false, "builds/" + leftBuild: false, "builds/" + keptDir: true, "builds/box-images": true,
		"git/left.git": false, "git/" + other + ".git": true, "runs/" + day + "git-left.git": true,
		"runs/" + day + "file-" + own: true,
	} {
		if present(root, p) != want {
			t.Errorf("%s: there %v, want %v", p, !want, want)
		}
	}
	if aside, _ := os.ReadDir(filepath.Join(git.Dir, ".gone")); len(aside) != 0 {
		t.Errorf("%d moved git copies are left", len(aside))
	}
	if _, err := os.Stat(cards.Path(shared)); err != nil {
		t.Errorf("the shared file is gone: %v", err)
	}
	log, _ := os.ReadFile(podlog)
	for _, ref := range []string{"demo:9", "left:2"} {
		if !strings.Contains(string(log), "rmi --ignore localhost/ao-project-"+ref) {
			t.Errorf("image %s was not removed", ref)
		}
	}
	if strings.Contains(string(log), "rmi --ignore localhost/ao-project-"+other) || strings.Contains(string(log), "ao-stack") {
		t.Errorf("an image that stays was removed:\n%s", log)
	}
}

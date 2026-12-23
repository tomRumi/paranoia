package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/launcher"
)

func present(root, p string) bool { _, err := os.Lstat(filepath.Join(root, p)); return err == nil }

func tree(t *testing.T, root string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o700)
		os.WriteFile(filepath.Join(root, p), []byte("x"), 0o600)
	}
}

// The app's cleanup reads the database: a run that ended loses its config and keeps its inbox and outbox, a run directory of no run goes to trash, the workspace of a deleted card goes to
// trash, a Done card's workspace goes to trash at its own sweep, and a live run is not touched.
func TestTheCleanupFollowsTheDatabase(t *testing.T) {
	ctx, pool := seeded(t, "rw", 970)
	root := t.TempDir()
	var uid string
	pool.QueryRow(ctx, `SELECT c.uid::text FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE r.run_key='k-rw'`).Scan(&uid)
	var name string
	pool.QueryRow(ctx, `SELECT container_name FROM ao.runs WHERE run_key='k-rw'`).Scan(&name)
	const gone = "99999999-9999-4999-8999-999999999999"
	tree(t, root, name+"/config/a", name+"/inbox/m", name+"/outbox/export/transcript.md", "ao-card-orphan/outbox/x", "ws-"+gone+"-engineer/work/f", launcher.WorkspaceName(uid, "engineer")+"/work/f")
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(root, "ao-card-orphan"), old, old)
	c := &cleaner{pool: pool, runDir: root}

	// the run is live: nothing of its directory goes, the orphan and the deleted card's workspace do
	pool.Exec(ctx, `UPDATE ao.runs SET started_at=now() WHERE run_key='k-rw'`)
	if _, err := c.dirs(ctx, time.Minute, false, ""); err != nil {
		t.Fatal(err)
	}
	if !present(root, name+"/config/a") || present(root, "ao-card-orphan") || !present(root, "trash/"+time.Now().UTC().Format("2006-01-02")+"/ao-card-orphan/outbox/x") || present(root, "ws-"+gone+"-engineer") {
		t.Fatalf("live run or orphan handled wrongly (config kept %v, orphan kept %v, deleted card's workspace kept %v)", present(root, name+"/config/a"), present(root, "ao-card-orphan"), present(root, "ws-"+gone+"-engineer"))
	}
	if !present(root, "trash/"+time.Now().UTC().Format("2006-01-02")+"/ws-"+gone+"-engineer/work/f") {
		t.Error("the workspace of a deleted card is not in trash")
	}

	// a refused push of this card left a ref in the project's repository
	var slug, key string
	pool.QueryRow(ctx, `SELECT p.slug, p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.uid=$1::uuid`, uid).Scan(&slug, &key)
	script, _ := filepath.Abs("../../ops/git/gitsync.sh")
	c.git = &gitsync.Store{Script: script, Dir: t.TempDir(), Image: "unused"}
	if err := c.git.Init(ctx, slug, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	repo, _ := c.git.Repo(slug)
	ref := "refs/unpushed/0123456789abcdef/card/" + key
	if out, err := exec.Command("git", "--git-dir="+repo, "update-ref", ref, "refs/heads/main").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	kept := func() bool {
		return exec.Command("git", "--git-dir="+repo, "rev-parse", "-q", "--verify", ref).Run() == nil
	}
	if _, err := c.dirs(ctx, time.Minute, false, ""); err != nil || !kept() {
		t.Fatalf("the kept ref of a card that is not Done: %v, kept %v", err, kept())
	}

	// the run ended an hour ago, the card is Done: config and the card's workspace go, inbox and outbox stay
	pool.Exec(ctx, `UPDATE ao.runs SET status='ok', ended_at=now()-interval '1 hour', work_back_at=now() WHERE run_key='k-rw'`)
	pool.Exec(ctx, `UPDATE ao.cards SET state='done' WHERE uid=$1::uuid`, uid)
	lines, err := c.card(ctx, uid) // what the Done transition asks: no grace
	if err != nil {
		t.Fatal(err)
	}
	if present(root, name+"/config") || !present(root, name+"/inbox/m") || !present(root, name+"/outbox/export/transcript.md") {
		t.Errorf("an ended run keeps its inbox and outbox: config %v inbox %v outbox %v (%v)", present(root, name+"/config"), present(root, name+"/inbox"), present(root, name+"/outbox/export/transcript.md"), lines)
	}
	if kept() {
		t.Errorf("the Done card's kept ref is still there: %v", lines)
	}
	if present(root, launcher.WorkspaceName(uid, "engineer")) {
		t.Errorf("the Done card's workspace is still there: %v", lines)
	}

	// the card is deleted: the outbox goes with it
	pool.Exec(ctx, `DELETE FROM ao.cards WHERE uid=$1::uuid`, uid)
	os.Chtimes(filepath.Join(root, name), old, old)
	if _, err := c.dirs(ctx, time.Minute, false, ""); err != nil {
		t.Fatal(err)
	}
	if present(root, name) || !present(root, "trash/"+time.Now().UTC().Format("2006-01-02")+"/"+name+"/outbox/export/transcript.md") {
		t.Error("the run directory of a deleted card must be in trash, with its outbox, and not in runs/")
	}
}

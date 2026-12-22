package agentfs

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The importer, against a real database: evidence rows that name files in a run's outbox become artifacts, and the files an agent planted do not.
func TestImportTurnsFilesIntoArtifactsAndRefusesTheHostileOnes(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hd := t.TempDir()
	os.WriteFile(filepath.Join(hd, "run"), []byte("#!/bin/sh\n"), 0o755)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: hd, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	runID, cardID, err := dbtest.InsertRun(ctx, pool, "imp-run", "rw", "", 700)
	if err != nil {
		t.Fatal(err)
	}
	runs, files := t.TempDir(), t.TempDir()
	box := filepath.Join(runs, "imp-run", "outbox")
	os.MkdirAll(filepath.Join(box, "evidence"), 0o755)
	secretDir := t.TempDir()
	os.WriteFile(filepath.Join(secretDir, "secret-id"), []byte("CANARY-BROKER-SECRET-ID"), 0o600)
	os.WriteFile(filepath.Join(box, "evidence", "report.txt"), []byte("a report\n"), 0o644)
	os.WriteFile(filepath.Join(box, "evidence", "evil.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(document.cookie)</script></svg>`), 0o644)
	os.Symlink(filepath.Join(secretDir, "secret-id"), filepath.Join(box, "evidence", "link"))
	syscall.Mkfifo(filepath.Join(box, "evidence", "pipe"), 0o644)
	f, _ := os.Create(filepath.Join(box, "evidence", "huge"))
	f.Truncate(3 << 20)
	f.Close()
	// a /work the agent has booby-trapped: a hook, core.fsmonitor and core.sshCommand that would run on the host if anything there ever ran git
	canary := filepath.Join(t.TempDir(), "executed-on-the-host")
	hook := "#!/bin/sh\ntouch " + canary + "\n"
	work := filepath.Join(runs, "imp-run", "work", ".git")
	os.MkdirAll(filepath.Join(work, "hooks"), 0o755)
	os.WriteFile(filepath.Join(work, "hooks", "pre-push"), []byte(hook), 0o755)
	os.WriteFile(filepath.Join(work, "hook.sh"), []byte(hook), 0o755)
	os.WriteFile(filepath.Join(work, "config"), []byte("[core]\n\tfsmonitor = "+filepath.Join(work, "hook.sh")+"\n\tsshCommand = "+filepath.Join(work, "hook.sh")+"\n"), 0o644)
	actor := int64(0)
	pool.QueryRow(ctx, `SELECT agent_id FROM ao.runs WHERE id=$1`, runID).Scan(&actor)
	for _, n := range []string{"report.txt", "evil.svg", "link", "pipe", "huge", "missing"} {
		if _, err := pool.Exec(ctx, `INSERT INTO ao.evidence(card_id,run_id,kind,title,outbox_path,created_by) VALUES ($1,$2,'report',$3,$4,$5)`, cardID, runID, n, "evidence/"+n, actor); err != nil {
			t.Fatal(err)
		}
	}
	im := &Importer{DB: pool, RunDir: runs, Files: files, MaxFile: 1 << 20}
	done := make(chan int, 1)
	go func() { n, _ := im.Pending(ctx); done <- n }()
	select {
	case n := <-done:
		if n != 6 {
			t.Errorf("%d rows finished, want 6 (two imported, four refused)", n)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the importer hung (a FIFO?)")
	}
	state := func(title string) (art, body, path string) {
		pool.QueryRow(ctx, `SELECT coalesce(artifact_id::text,''), coalesce(body,''), coalesce(outbox_path,'') FROM ao.evidence WHERE title=$1`, title).Scan(&art, &body, &path)
		return
	}
	for _, ok := range []string{"report.txt", "evil.svg"} {
		if a, _, p := state(ok); a == "" || p == "" {
			t.Errorf("%s was not imported (artifact %q)", ok, a)
		}
	}
	for n, why := range map[string]string{"link": "leaves the run's outbox", "pipe": "not a regular file", "huge": "too big", "missing": "could not be read"} {
		a, body, p := state(n)
		if a != "" || p != "" || !strings.Contains(body, why) {
			t.Errorf("%s: artifact %q path %q body %q, want a refusal saying %q", n, a, p, body, why)
		}
	}
	if _, err := os.Stat(canary); err == nil {
		t.Error("something on the host ran a program from the agent's /work/.git")
	}
	// the canary never reached the artifact store
	filepath.WalkDir(files, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "CANARY") {
				t.Errorf("a secret was copied into the artifact store: %s", p)
			}
		}
		return nil
	})
	// the SVG is stored but is a download, never shown inline: the serving code asks store.Sniff
	var sha string
	pool.QueryRow(ctx, `SELECT a.sha256 FROM ao.evidence e JOIN ao.artifacts a ON a.id=e.artifact_id WHERE e.title='evil.svg'`).Scan(&sha)
	b, _ := os.ReadFile(filepath.Join(files, sha[:2], sha))
	if _, inline := store.Sniff(b, "evil.svg"); inline {
		t.Error("an SVG with a script would be shown inline")
	}
	// a second round changes nothing and re-reads nothing it refused
	if n, _ := im.Pending(ctx); n != 0 {
		t.Errorf("a second round finished %d rows", n)
	}
}

// A host fault is not a verdict on the file (finding 7): when the artifact store cannot be written, the row keeps its path and the import is tried again at the next round; the file is
// imported once the store is back. (Cause: every error of the import cleared the path, so a full disk for one round lost the evidence for ever.)
func TestAnUnwritableArtifactStoreLosesNoEvidence(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hd := t.TempDir()
	os.WriteFile(filepath.Join(hd, "run"), []byte("#!/bin/sh\n"), 0o755)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: hd, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	runID, cardID, err := dbtest.InsertRun(ctx, pool, "imp-run2", "rw", "", 701)
	if err != nil {
		t.Fatal(err)
	}
	runs := t.TempDir()
	box := filepath.Join(runs, "imp-run2", "outbox", "evidence")
	os.MkdirAll(box, 0o755)
	os.WriteFile(filepath.Join(box, "report.txt"), []byte("a report\n"), 0o644)
	files := filepath.Join(t.TempDir(), "store")
	os.WriteFile(files, []byte("a file where the store directory should be"), 0o644) // MkdirAll fails: the store is unusable
	var actor int64
	pool.QueryRow(ctx, `SELECT agent_id FROM ao.runs WHERE id=$1`, runID).Scan(&actor)
	pool.Exec(ctx, `INSERT INTO ao.evidence(card_id,run_id,kind,title,outbox_path,created_by) VALUES ($1,$2,'report','r','evidence/report.txt',$3)`, cardID, runID, actor)
	im := &Importer{DB: pool, RunDir: runs, Files: files}
	if n, err := im.Pending(ctx); err != nil || n != 0 {
		t.Fatalf("with the store unusable the import finished %d (%v)", n, err)
	}
	var path *string
	var art *int64
	pool.QueryRow(ctx, `SELECT outbox_path, artifact_id FROM ao.evidence WHERE run_id=$1`, runID).Scan(&path, &art)
	if path == nil || art != nil {
		t.Fatalf("the row lost its path (%v) or got an artifact (%v) while the store was down", path, art)
	}
	os.Remove(files) // the store is back
	if n, err := im.Pending(ctx); err != nil || n != 1 {
		t.Fatalf("after the store came back the import finished %d (%v)", n, err)
	}
	pool.QueryRow(ctx, `SELECT outbox_path, artifact_id FROM ao.evidence WHERE run_id=$1`, runID).Scan(&path, &art)
	if art == nil {
		t.Fatal("the evidence was never imported")
	}
}

// R4-6: the kind of a stored file is what its bytes say. A file attached as a screenshot that is not an image is refused in words the agent can act on, no artifact is stored for it, and a gate that needs
// a screenshot rightly finds it missing; a real PNG or JPEG passes. The same file attached as a report is stored (only a kind that has a type judges the bytes).
func TestAScreenshotMustBeAnImageByItsBytesAndTheGateReadsTheStoredFact(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hd := t.TempDir()
	os.WriteFile(filepath.Join(hd, "run"), []byte("#!/bin/sh\n"), 0o755)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: hd, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	runID, cardID, err := dbtest.InsertRun(ctx, pool, "imp-shot", "rw", "", 702)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=$1)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$1)||':x' WHERE id=$2`, cardID, runID); err != nil {
		t.Fatal(err)
	}
	runs, files := t.TempDir(), t.TempDir()
	ev := filepath.Join(runs, "imp-shot", "outbox", "evidence")
	os.MkdirAll(ev, 0o755)
	var pngb, jpgb bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	png.Encode(&pngb, img)
	jpeg.Encode(&jpgb, img, nil)
	page := []byte("<!doctype html><html><body>a page, not a picture</body></html>")
	os.WriteFile(filepath.Join(ev, "shot.html"), page, 0o644)
	os.WriteFile(filepath.Join(ev, "shot.png"), pngb.Bytes(), 0o644)
	os.WriteFile(filepath.Join(ev, "shot.jpg"), jpgb.Bytes(), 0o644)
	os.WriteFile(filepath.Join(ev, "named.png"), page, 0o644) // an html page that wears an image's name
	actor := int64(0)
	pool.QueryRow(ctx, `SELECT agent_id FROM ao.runs WHERE id=$1`, runID).Scan(&actor)
	add := func(kind, title, path string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO ao.evidence(card_id,run_id,kind,title,outbox_path,created_by) VALUES ($1,$2,$3,$4,$5,$6)`, cardID, runID, kind, title, path, actor); err != nil {
			t.Fatal(err)
		}
	}
	// the Build gate of the software graphs wants a screenshot: the same entry, alone
	if _, err := pool.Exec(ctx, `UPDATE ao.projects SET evidence=jsonb_build_object('kind','web','url','https://site.example') WHERE id=(SELECT project_id FROM ao.cards WHERE id=$1)`, cardID); err != nil { // a screenshot is asked only of a web project (evidence.Asked)
		t.Fatal(err)
	}
	gate := &graph.Node{ID: "n1", Type: "gate"}
	gate.Cfg.Evidence = graph.EvidenceList{{Kind: "screenshot", Label: "Screenshot", Required: true}}
	missing := func() []string {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		m, err := evidence.Checker{}.Check(ctx, tx, cardID, gate, 0)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	im := &Importer{DB: pool, RunDir: runs, Files: files}

	add("screenshot", "html as screenshot", "evidence/shot.html")
	add("screenshot", "html named png", "evidence/named.png")
	add("report", "html as report", "evidence/shot.html")
	im.Pending(ctx)
	var art, body string
	pool.QueryRow(ctx, `SELECT coalesce(artifact_id::text,''), coalesce(body,'') FROM ao.evidence WHERE title='html as screenshot'`).Scan(&art, &body)
	if art != "" || !strings.Contains(body, "evidence/shot.html is text/html, not an image: a screenshot must be a PNG, JPEG or WebP image") {
		t.Errorf("an .html attached as a screenshot: artifact %q, words %q; want it refused in words the agent can act on", art, body)
	}
	pool.QueryRow(ctx, `SELECT coalesce(artifact_id::text,''), coalesce(body,'') FROM ao.evidence WHERE title='html named png'`).Scan(&art, &body)
	if art != "" || !strings.Contains(body, "is text/html, not an image") {
		t.Errorf("an html page named .png: artifact %q, words %q; the bytes decide, not the name", art, body)
	}
	if n := 0; pool.QueryRow(ctx, `SELECT count(*) FROM ao.evidence WHERE title='html as report' AND artifact_id IS NOT NULL`).Scan(&n) != nil || n != 1 {
		t.Error("the same file attached as a report was not stored: only a kind that has a type judges the bytes")
	}
	if m := missing(); len(m) != 1 {
		t.Errorf("the gate passed on a screenshot that is a web page (missing = %v)", m)
	}

	add("screenshot", "real png", "evidence/shot.png")
	im.Pending(ctx)
	if m := missing(); len(m) != 0 {
		t.Errorf("the gate did not pass on a real PNG (missing = %v)", m)
	}
	add("screenshot", "real jpeg", "evidence/shot.jpg")
	im.Pending(ctx)
	if n := 0; pool.QueryRow(ctx, `SELECT count(*) FROM ao.evidence WHERE kind='screenshot' AND artifact_id IS NOT NULL AND title IN ('real png','real jpeg')`).Scan(&n) != nil || n != 2 {
		t.Errorf("a real PNG and a real JPEG are both stored, got %d", n)
	}
}

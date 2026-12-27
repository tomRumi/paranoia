package ops

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The request is one line in the file the box watches, and one history row under the actor's name; where updating is not set up nothing is written and the words say so.
func TestDeployRequestWritesTheFileAndTheHistoryRow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AO_DEPLOY_REQUEST", filepath.Join(dir, "run", "request"))
	t.Setenv("AO_DEPLOY_STATUS", filepath.Join(dir, "status.json"))
	pool := newDB(t, "")
	d := Deploy{DB: pool}
	ctx := context.Background()
	if err := d.Request(ctx, 1, "owner", "", ""); err == nil || !strings.Contains(err.Error(), "not set up") {
		t.Fatalf("no request directory: %v", err)
	}
	if _, err := os.Stat(DeployRequestPath()); err == nil {
		t.Fatal("a request was written where updating is not set up")
	}
	os.MkdirAll(filepath.Dir(DeployRequestPath()), 0o755)
	if err := d.Request(ctx, 1, "owner", "", ""); err == nil || !strings.Contains(err.Error(), "not set up") {
		t.Fatalf("a request directory without the box's updates mark: %v", err)
	}
	os.WriteFile(filepath.Join(filepath.Dir(DeployRequestPath()), "updates"), nil, 0o644)
	var actor int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='deputy-owner'`).Scan(&actor)
	if err := d.Request(ctx, actor, "deputy-owner", "", ""); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(DeployRequestPath())
	if !strings.HasSuffix(string(b), " deputy-owner\n") {
		t.Errorf("the request line: %q", b)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='deploy.requested' AND actor_id=$1`, actor).Scan(&n)
	if n != 1 {
		t.Errorf("%d history rows", n)
	}
	if w, _ := d.StatusWords(ctx); !strings.Contains(w, "No update has run yet") || !strings.Contains(w, "waits for the box") {
		t.Errorf("status words: %q", w)
	}
	os.WriteFile(DeployStatusPath(), []byte(`{"state":"deployed","text":"ok","at":"2999-01-01T00:00:00Z","rev":"abc","version":"v1"}`), 0o644)
	if w, _ := d.StatusWords(ctx); !strings.Contains(w, "deployed") || strings.Contains(w, "waits for the box") {
		t.Errorf("status words after the box answered: %q", w)
	}
}

// Connect harness-memory (Memory page, deputy-owner memory_connect) is the same request file with the kind "memory" as its third word: it needs only the box's request directory, not the
// updates mark (no Forgejo, no read credential), it writes one history row, and it refuses in words where memory is connected already or the box takes no requests.
func TestTheMemoryRequestIsTheRequestFileWithItsKind(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AO_DEPLOY_REQUEST", filepath.Join(dir, "run", "request"))
	t.Setenv("AO_DEPLOY_STATUS", filepath.Join(dir, "status.json"))
	t.Setenv("AO_MEMORY_URL", "")
	pool := newDB(t, "")
	d := Deploy{DB: pool}
	ctx := context.Background()
	if d.CanAsk() {
		t.Fatal("CanAsk without a request directory")
	}
	if err := d.RequestMemory(ctx, 1, "owner"); err == nil || !strings.Contains(err.Error(), "takes no requests") {
		t.Fatalf("no request directory: %v", err)
	}
	os.MkdirAll(filepath.Dir(DeployRequestPath()), 0o755)
	if d.SetUp() || !d.CanAsk() {
		t.Fatalf("a request directory without the updates mark: SetUp %v, CanAsk %v", d.SetUp(), d.CanAsk())
	}
	if err := d.RequestMemory(ctx, 1, "owner"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(DeployRequestPath())
	if !strings.HasSuffix(string(b), " owner memory\n") || d.RequestKind() != "memory" {
		t.Errorf("the request line: %q (kind %q)", b, d.RequestKind())
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='memory.connect.requested'`).Scan(&n)
	if n != 1 {
		t.Errorf("%d history rows", n)
	}
	t.Setenv("AO_MEMORY_URL", "http://127.0.0.1:8766")
	if !MemoryConnected() {
		t.Fatal("MemoryConnected with an address")
	}
	if err := d.RequestMemory(ctx, 1, "owner"); err == nil || !strings.Contains(err.Error(), "already connected") {
		t.Errorf("memory connected: %v", err)
	}
}

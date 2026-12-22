package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// Engine review F1 (2026-11-11): a restore is asked once. The connector refused one; the owner moved the card on instead of pressing Re-run; weeks later the card blocked for an
// unrelated reason and its Re-run re-armed the old failed restore, so the tick put the target back before it re-ran the step. The card owns the one restore that is asked now; a
// Re-run re-asks that one only. This goes through the real guard and the seed's fake connector, whose restore refuses a point it does not know and writes restored-<id> when it restores.

func restoredFiles(t *testing.T, dir string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, "restored-*"))
	return m
}

func TestAnOldFailedRestoreIsNotAskedAgainByALaterUnrelatedReRun(t *testing.T) {
	dir := t.TempDir()
	w := NewWorld(t, Options{Guard: map[string]any{"state_dir": dir}})
	id := atTheGate(t, w, "old failed restore")
	known, _ := filepath.Glob(filepath.Join(dir, "id-*"))
	if len(known) == 0 {
		t.Fatal("the connector holds no restore point (the test's premise)")
	}
	hide := map[string][]byte{} // the connector forgets its points: the restore is refused
	for _, f := range known {
		b, _ := os.ReadFile(f)
		hide[f] = b
		os.Remove(f)
	}
	if err := restoreCmd(w, w.AsOwner(), id, "start"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if v := w.View(id); v.State != "blocked" || !strings.Contains(v.Detail, "refused") {
		t.Fatalf("the connector must have refused and the card be Blocked saying so: %s", v)
	}
	if st := w.Str(`SELECT status FROM ao.effects WHERE kind='restore' AND card_id=$1`, id); st != "failed" {
		t.Fatalf("the refused restore must be failed, not %q", st)
	}
	for f, b := range hide { // from now on a restore WOULD succeed: any restore the engine makes shows as a restored-<id> file
		os.WriteFile(f, b, 0o644)
	}
	back := w.View(id).BlockedFrom
	if err := w.Move(id, back); err != nil { // the owner moves the card on instead of pressing Re-run
		t.Fatal(err)
	}
	w.Settle()
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "cancel", Card: id}); err != nil { // a later, unrelated Blocked
		t.Fatalf("cancel: %v (%s)", err, w.View(id))
	}
	v := w.View(id)
	if v.State != "blocked" {
		t.Fatalf("the cancel must block the card: %s", v)
	}
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "rerun", Card: id, Node: v.Node}); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if r := restoredFiles(t, dir); len(r) != 0 {
		t.Fatalf("a Re-run for an unrelated failure put the target back (%v): the old refused restore was asked again", r)
	}
	if st := w.Str(`SELECT status FROM ao.effects WHERE kind='restore' AND card_id=$1`, id); st == "started" || st == "done" {
		t.Fatalf("the old restore is %q after an unrelated Re-run", st)
	}
	w.RequireHealthy("after an unrelated Re-run")
}

// The other half: the restore the connector refused IS the current request while the card stays Blocked by it, and Re-run asks for that one again (the contract that was already there).
func TestReRunAsksAgainForTheRestoreTheConnectorJustRefused(t *testing.T) {
	dir := t.TempDir()
	w := NewWorld(t, Options{Guard: map[string]any{"state_dir": dir}})
	id := atTheGate(t, w, "refused restore, re-run")
	known, _ := filepath.Glob(filepath.Join(dir, "id-*"))
	hide := map[string][]byte{}
	for _, f := range known {
		b, _ := os.ReadFile(f)
		hide[f] = b
		os.Remove(f)
	}
	if err := restoreCmd(w, w.AsOwner(), id, "start"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	for f, b := range hide {
		os.WriteFile(f, b, 0o644)
	}
	v := w.View(id)
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "rerun", Card: id, Node: v.Node}); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if r := restoredFiles(t, dir); len(r) != 1 {
		t.Fatalf("Re-run must ask the refused restore again, once: restored %v", r)
	}
	if st := w.Str(`SELECT status FROM ao.effects WHERE kind='restore' AND card_id=$1`, id); st != "done" {
		t.Fatalf("the re-asked restore must be done, not %q", st)
	}
}

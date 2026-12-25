package launcher

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	uidA = "11111111-1111-4111-8111-111111111111"
	uidB = "22222222-2222-4222-8222-222222222222"
)

func mkTree(t *testing.T, root string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		full := filepath.Join(root, p)
		if strings.HasSuffix(p, "/") {
			os.MkdirAll(full, 0o700)
			continue
		}
		os.MkdirAll(filepath.Dir(full), 0o700)
		os.WriteFile(full, []byte("x"), 0o600)
	}
}

func onDisk(root, p string) bool { _, err := os.Lstat(filepath.Join(root, p)); return err == nil }

func old(t *testing.T, root, name string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	os.Chtimes(filepath.Join(root, name), at, at)
}

// What a run made is gone when the run is over, except its outbox (the transcript and the evidence) while its card exists; a run the database does not know (its card or chat was
// deleted) goes whole; a live run and a young unknown directory are not touched.
func TestAnEndedRunKeepsOnlyItsOutbox(t *testing.T) {
	root := t.TempDir()
	mkTree(t, root,
		"ao-card-ended/config/a.json", "ao-card-ended/inbox/m.md", "ao-card-ended/outbox/export/transcript.md",
		"ao-card-live/config/a.json", "ao-card-live/outbox/events.jsonl",
		"ao-card-fresh/config/a.json", "ao-card-fresh/outbox/events.jsonl",
		"ao-card-gone/config/a.json", "ao-card-gone/outbox/export/transcript.md",
		"ao-card-new/config/a.json", "ao-card-new/outbox/x",
		"ws-"+uidA+"-engineer/work/f", "trash/2026-11-01/x/f", "other/nothing")
	for _, n := range []string{"ao-card-gone"} {
		old(t, root, n, time.Hour)
	}
	now := time.Now()
	known := map[string]RunState{
		"ao-card-ended": {Ended: true, EndedAt: now.Add(-time.Hour)},
		"ao-card-live":  {},
		"ao-card-fresh": {Ended: true, EndedAt: now.Add(-time.Minute)},
	}
	names := RunDirNames(root)
	if !slices.Contains(names, "ao-card-ended") || slices.Contains(names, "ws-"+uidA+"-engineer") || slices.Contains(names, "trash") || slices.Contains(names, "other") {
		t.Fatalf("the run directories are %v", names)
	}
	acts, err := SweepRunDirs(root, names, known, now, 10*time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{
		"ao-card-ended/config": false, "ao-card-ended/inbox/m.md": true, "ao-card-ended/outbox/export/transcript.md": true,
		"ao-card-live/config/a.json": true, "ao-card-live/outbox/events.jsonl": true,
		"ao-card-fresh/config/a.json":     true,  // ended a minute ago: inside the grace
		"ao-card-gone":                    false, // no run row: the card is deleted
		"ao-card-new/outbox/x":            true,  // no row but made a moment ago: its row may not be visible yet
		"ws-" + uidA + "-engineer/work/f": true, "trash/2026-11-01/x/f": true, "other/nothing": true,
	} {
		if onDisk(root, p) != want {
			t.Errorf("%s: present %v, want %v (%v)", p, onDisk(root, p), want, acts)
		}
	}
	if len(acts) != 2 {
		t.Errorf("one line per directory touched, got %v", acts)
	}
}

// The folder of a run whose session was deleted goes to trash as soon as the run has ended, its transcript with it.
func TestTheRunDirectoryOfADeletedSessionGoesToTrash(t *testing.T) {
	root := t.TempDir()
	mkTree(t, root, "ao-chat-gone/outbox/export/transcript.md", "ao-chat-live/outbox/x")
	now := time.Now()
	known := map[string]RunState{"ao-chat-gone": {Ended: true, EndedAt: now, Deleted: true}, "ao-chat-live": {Deleted: true}}
	if _, err := SweepRunDirs(root, RunDirNames(root), known, now, 10*time.Minute, false); err != nil {
		t.Fatal(err)
	}
	if onDisk(root, "ao-chat-gone") || !onDisk(root, "ao-chat-live/outbox/x") {
		t.Errorf("gone %v, live %v", onDisk(root, "ao-chat-gone"), onDisk(root, "ao-chat-live/outbox/x"))
	}
}

func TestADryRunRemovesNothing(t *testing.T) {
	root := t.TempDir()
	mkTree(t, root, "ao-card-ended/config/a.json", "ao-card-ended/outbox/x", "ao-card-gone/outbox/x")
	old(t, root, "ao-card-gone", time.Hour)
	known := map[string]RunState{"ao-card-ended": {Ended: true, EndedAt: time.Now().Add(-time.Hour)}}
	acts, _ := SweepRunDirs(root, RunDirNames(root), known, time.Now(), 10*time.Minute, true)
	if len(acts) != 2 || !onDisk(root, "ao-card-ended/config/a.json") || !onDisk(root, "ao-card-gone/outbox/x") {
		t.Fatalf("dry run: %v", acts)
	}
}

// A workspace goes to trash when its owner is gone: its card or chat was deleted, or it is a check workspace of a Done card whose check has ended. The workspace of a chat that exists
// keeps its /state: the next message resumes that session.
func TestAWorkspaceWhoseOwnerIsGoneGoesToTrash(t *testing.T) {
	root := t.TempDir()
	mkTree(t, root,
		"ws-"+uidA+"-engineer/work/f", "ws-"+uidB+"-tester/work/f", // A exists, B was deleted
		"ws-chat-7-deputy-owner/state/session", "ws-chat-8-deputy-owner/state/session", // chat 7 exists, 8 was deleted
		"ws-check-"+uidA+"-deputy-owner/state/s", "ws-check-"+uidB+"-deputy-owner/state/s")
	o := Owners{Cards: map[string]bool{uidA: true}, Chats: map[string]bool{"7": true}, Done: map[string]bool{uidA: true}, Busy: map[string]bool{}}
	acts, err := SweepOwnerlessWorkspaces(root, dirs(root), o, nil, time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{
		"ws-" + uidA + "-engineer/work/f": true, "ws-" + uidB + "-tester": false,
		"ws-chat-7-deputy-owner/state/session": true, "ws-chat-8-deputy-owner": false,
		"ws-check-" + uidA + "-deputy-owner": false, "ws-check-" + uidB + "-deputy-owner": false,
	} {
		if onDisk(root, p) != want {
			t.Errorf("%s: present %v, want %v (%v)", p, onDisk(root, p), want, acts)
		}
	}
	day := filepath.Join("trash", time.Now().UTC().Format("2006-01-02"))
	if !onDisk(root, filepath.Join(day, "ws-"+uidB+"-tester", "work", "f")) {
		t.Errorf("the deleted card's workspace is not in trash: %v", acts)
	}
	// a check still running keeps its workspace
	mkTree(t, root, "ws-check-"+uidA+"-deputy-owner2/state/s")
	o.Busy[uidA] = true
	SweepOwnerlessWorkspaces(root, dirs(root), o, nil, time.Now(), false)
	if !onDisk(root, "ws-check-"+uidA+"-deputy-owner2/state/s") {
		t.Error("the workspace of a check in flight was moved")
	}
}

func dirs(root string) []string {
	n, _ := WorkspaceNames(root)
	return n
}

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Seed retires the seed notes whose line left the files, so a seed directory that is not one (a typo in --seed-dir) must be refused before anything is called: read as "no lines" it
// would retire every seed note of every namespace.
func TestMemorySeedRefusesADirectoryThatIsNotASeed(t *testing.T) {
	t.Setenv("AO_MEMORY_URL", "http://127.0.0.1:1")
	t.Setenv("AO_DSN", "postgres://nobody@127.0.0.1:1/none")
	if rc := memoryCmd(context.Background(), []string{"seed", "--seed-dir", t.TempDir()}); rc != 2 {
		t.Fatalf("ao memory seed on an empty directory returned %d, want 2 (refused before any call)", rc)
	}
}

// The owner's project is not seed data (its memory restores with the owner's notes): a deploy's `ao memory seed` must not read "no folder" as "no notes", which would retire every
// seed note of that project's namespace on the live box. Red before: a project or agent without a folder was seeded with no notes. Shared memory has no such exemption.
func TestMemorySeedLeavesANamespaceWithNoSeedFolder(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "projects", "demo", "memory"), 0o755)
	os.WriteFile(filepath.Join(root, "projects", "demo", "memory", "notes.md"), []byte("- demo purpose: a sample.\n"), 0o644)
	if notes, ok, err := seedNotes("project", filepath.Join(root, "projects", "demo", "memory")); err != nil || !ok || len(notes) != 1 {
		t.Errorf("a seed project's folder: %v %v %v, want its one note", notes, ok, err)
	}
	if _, ok, err := seedNotes("project", filepath.Join(root, "projects", "owners-site", "memory")); err != nil || ok {
		t.Errorf("a project with no seed folder: ok=%v err=%v, want left alone", ok, err)
	}
	if _, ok, err := seedNotes("agent", filepath.Join(root, "agents", "deputy-owner", "memory")); err != nil || ok {
		t.Errorf("an agent with no seed folder: ok=%v err=%v, want left alone", ok, err)
	}
	if _, ok, _ := seedNotes("shared", filepath.Join(root, "shared", "memory")); !ok {
		t.Error("shared memory is always the seed's")
	}
}

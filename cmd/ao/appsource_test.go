package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// recorder is a gitsync script that only writes down how it was called, so the test sees which command the launcher's Work step chose for a spec.
func recorder(t *testing.T) (*gitsync.Store, func() string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	sc := filepath.Join(dir, "gitsync.sh")
	os.WriteFile(sc, []byte("#!/bin/sh\necho \"$@\" >> "+log+"\nexit 0\n"), 0o755)
	repos := filepath.Join(dir, "repos")
	for _, p := range []string{"paranoia", "site"} { // both projects keep a repository
		os.MkdirAll(filepath.Join(repos, p+".git"), 0o755)
		os.WriteFile(filepath.Join(repos, p+".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	}
	return &gitsync.Store{Script: sc, Dir: repos, Image: "img"}, func() string { b, _ := os.ReadFile(log); return strings.TrimSpace(string(b)) }
}

// Slice 5 (DO knowledge): a run with no project and no card (a chat turn, a deputy check) gets the source project's repository in /work at the commit this build is, never a card's branch;
// a card's run is prepared as before.
func TestACardlessRunGetsTheSourceProjectsRepositoryAtTheRunningRevision(t *testing.T) {
	gs, calls := recorder(t)
	source := func(context.Context) (string, error) { return "paranoia", nil }
	rev := strings.Repeat("c", 40)
	work := workOf(gs, source, rev)
	ctx := context.Background()

	if err := work(ctx, contract.WakeSpec{CardUID: "chat-7", Agent: "deputy-owner"}, "/w"); err != nil {
		t.Fatal(err)
	}
	if got := calls(); !strings.Contains(got, "has "+filepath.Join(gs.Dir, "paranoia.git")+" "+rev) || !strings.Contains(got, "snapshot "+filepath.Join(gs.Dir, "paranoia.git")+" /w img "+rev) {
		t.Fatalf("a card-less run must snapshot the source project's repository at %s, the script was called:\n%s", rev, got)
	}
	if strings.Contains(calls(), "prepare") {
		t.Fatal("a card-less run was prepared on a card's branch")
	}

	if err := work(ctx, contract.WakeSpec{Project: "site", CardKey: "S-3", CardUID: "u", Agent: "engineer"}, "/w2"); err != nil {
		t.Fatal(err)
	}
	if got := calls(); !strings.Contains(got, "prepare "+filepath.Join(gs.Dir, "site.git")+" /w2 img card/S-3") {
		t.Fatalf("a card's run is prepared on its card's branch, got:\n%s", got)
	}
}

// A build that knows no revision ("unknown": a build from no release) takes main: the empty revision.
func TestACardlessRunOfABuildWithNoRevisionTakesMain(t *testing.T) {
	gs, calls := recorder(t)
	work := workOf(gs, func(context.Context) (string, error) { return "paranoia", nil }, "unknown")
	if err := work(context.Background(), contract.WakeSpec{CardUID: "chat-1", Agent: "a"}, "/w"); err != nil {
		t.Fatal(err)
	}
	if got := calls(); !strings.HasSuffix(got, "snapshot "+filepath.Join(gs.Dir, "paranoia.git")+" /w img") || strings.Contains(got, "has ") {
		t.Fatalf("with no revision the snapshot is of main and no revision is looked for, got:\n%s", got)
	}
}

// With no source project named a card-less run has nothing to show: /work stays as it was, and that is no error.
func TestACardlessRunWithNoSourceProjectGetsNothing(t *testing.T) {
	gs, calls := recorder(t)
	work := workOf(gs, func(context.Context) (string, error) { return "", nil }, strings.Repeat("c", 40))
	if err := work(context.Background(), contract.WakeSpec{CardUID: "chat-1", Agent: "a"}, "/w"); err != nil || calls() != "" {
		t.Fatalf("no source project: want nothing done, got %v and %q", err, calls())
	}
}

// The source project is the owner's setting (source_project), read at every start: none until it is named, and a change holds at once.
func TestTheSourceProjectIsTheOwnersSetting(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	src := sourceProject(pool)
	if got, err := src(ctx); err != nil || got != "" {
		t.Fatalf("before it is named: %q %v", got, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.settings(key,value) VALUES ('source_project','"paranoia"')`); err != nil {
		t.Fatal(err)
	}
	if got, err := src(ctx); err != nil || got != "paranoia" {
		t.Fatalf("named: %q %v", got, err)
	}
}

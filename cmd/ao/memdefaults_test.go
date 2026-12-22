package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The default notes are sown once per install: the history row is the record, it is written only after every note was learned, and a missing directory is nothing to sow.
func TestSowDefaultsOncePerInstall(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','system') ON CONFLICT (name) DO NOTHING`) // the seed makes it on a real install
	seed := t.TempDir()
	os.MkdirAll(filepath.Join(seed, "shared", "defaults"), 0o755)
	os.WriteFile(filepath.Join(seed, "shared", "defaults", "a.md"), []byte("- default rule a: x\n- default rule b: y\n"), 0o644)
	var learned []string
	fail := true
	call := func(tool string, args map[string]any) (string, error) {
		if tool == "learn" {
			if fail && len(learned) == 1 {
				return "", errors.New("memory is down")
			}
			if args["kind"] != memory.DefaultKind || args["project"] != memory.Shared {
				t.Errorf("learn args %v", args)
			}
			learned = append(learned, args["text"].(string))
		}
		return "", nil
	}
	rows := func() (n int) {
		db.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE kind='config' AND action='memory.defaults'`).Scan(&n)
		return
	}
	if _, err := sowDefaults(ctx, db, call, seed); err == nil || rows() != 0 {
		t.Fatalf("a failed sowing wrote its record (err %v, rows %d)", err, rows())
	}
	fail, learned = false, nil
	msg, err := sowDefaults(ctx, db, call, seed)
	if err != nil || len(learned) != 2 || rows() != 1 || !strings.Contains(msg, "2") {
		t.Fatalf("sowing: %q %v, learned %v, rows %d", msg, err, learned, rows())
	}
	learned = nil
	if msg, err = sowDefaults(ctx, db, call, seed); err != nil || len(learned) != 0 || rows() != 1 || !strings.Contains(msg, "before") {
		t.Fatalf("a second run sowed again: %q %v %v", msg, err, learned)
	}
}

func TestSowDefaultsWithNoDirectoryIsNotAnError(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	msg, err := sowDefaults(ctx, db, func(string, map[string]any) (string, error) { t.Error("called"); return "", nil }, t.TempDir())
	var n int
	db.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='memory.defaults'`).Scan(&n)
	if err != nil || n != 0 || msg == "" {
		t.Fatalf("%q %v rows %d", msg, err, n)
	}
}

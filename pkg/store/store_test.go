package store

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestKnownSortsAndFindsTop(t *testing.T) {
	fsys := fstest.MapFS{"0002_b.sql": {}, "0001_a.sql": {}, "readme.txt": {}, "0010_c.sql": {}}
	ms, top, err := Known(fsys)
	if err != nil || top != 10 || len(ms) != 3 || ms[0].version != 1 || ms[2].version != 10 {
		t.Fatalf("got %v %d %v", ms, top, err)
	}
}

func TestKnownRejectsUnnumbered(t *testing.T) {
	if _, _, err := Known(fstest.MapFS{"abc.sql": {}}); err == nil {
		t.Fatal("expected error")
	}
}

// Two migration files with one number would both claim one schema version: Known refuses the pair by name.
func TestTwoMigrationsWithOneNumberAreRefused(t *testing.T) {
	files := fstest.MapFS{
		"0001_a.sql":            {Data: []byte("SELECT 1;")},
		"0690_one_branch.sql":   {Data: []byte("SELECT 1;")},
		"0690_other_branch.sql": {Data: []byte("SELECT 1;")},
	}
	_, _, err := Known(files)
	if err == nil {
		t.Fatal("Known accepted two migrations numbered 690")
	}
	for _, want := range []string{"0690_one_branch.sql", "0690_other_branch.sql"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %s: %v", want, err)
		}
	}
}

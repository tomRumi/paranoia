package agentfs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// T-SEC against the host side of the outbox: a path the agent chose is hostile input.
func TestHostileFilesAreRefusedAndNeverHang(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "role-id")
	os.WriteFile(secret, []byte("CANARY-APPROLE-SECRET"), 0o600)
	box := t.TempDir()
	os.MkdirAll(filepath.Join(box, "evidence"), 0o755)
	os.WriteFile(filepath.Join(box, "evidence", "ok.txt"), []byte("fine\n"), 0o644)
	os.Symlink(secret, filepath.Join(box, "evidence", "abs-link"))                         // absolute symlink to a file outside
	os.Symlink("../../"+filepath.Base(outside)+"/role-id", filepath.Join(box, "rel-link")) // relative symlink out
	os.Symlink("ok.txt", filepath.Join(box, "evidence", "inner-link"))                     // a symlink that stays inside is fine
	syscall.Mkfifo(filepath.Join(box, "events.jsonl"), 0o644)                              // a FIFO nobody writes to
	os.Symlink("/dev/zero", filepath.Join(box, "zero"))
	big, _ := os.Create(filepath.Join(box, "big"))
	big.Truncate(5 << 20)
	big.Close()
	tr, err := Open(box)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	within := func(name string, f func()) {
		done := make(chan struct{})
		go func() { f(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("%s hung", name)
		}
	}
	within("ok", func() {
		if b, err := tr.ReadFile("evidence/ok.txt", 1<<20); err != nil || string(b) != "fine\n" {
			t.Errorf("a regular file: %q %v", b, err)
		}
	})
	within("inner link", func() {
		if b, err := tr.ReadFile("evidence/inner-link", 1<<20); err != nil || string(b) != "fine\n" {
			t.Errorf("a symlink inside the tree: %q %v", b, err)
		}
	})
	for _, p := range []string{"evidence/abs-link", "rel-link", "../" + filepath.Base(outside) + "/role-id", "/etc/passwd", "evidence/../../x", "zero"} {
		p := p
		within(p, func() {
			b, err := tr.ReadFile(p, 1<<20)
			if err == nil || strings.Contains(string(b), "CANARY") {
				t.Errorf("%q was read: %q", p, b)
			}
			if err != nil && !errors.Is(err, ErrEscapes) { // the refusal is typed, so the importer's words do not depend on the standard library's text
				t.Errorf("%q was refused as %v, want ErrEscapes", p, err)
			}
		})
	}
	within("fifo", func() {
		if _, err := tr.ReadFile("events.jsonl", 1<<20); !errors.Is(err, ErrNotRegular) {
			t.Errorf("a FIFO: %v", err)
		}
		if _, err := tr.Tail("events.jsonl", 1<<20); !errors.Is(err, ErrNotRegular) {
			t.Errorf("a FIFO tail: %v", err)
		}
	})
	within("big", func() {
		if _, err := tr.ReadFile("big", 1<<20); !errors.Is(err, ErrTooBig) {
			t.Errorf("a big file: %v", err)
		}
		if b, err := tr.Tail("big", 100); err != nil || len(b) != 100 {
			t.Errorf("tail of a big file: %d %v", len(b), err)
		}
	})
}

func TestTailReturnsTheEnd(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "log"), []byte(strings.Repeat("a", 100)+"END"), 0o644)
	tr, _ := Open(d)
	defer tr.Close()
	b, err := tr.Tail("log", 10)
	if err != nil || string(b) != strings.Repeat("a", 7)+"END" {
		t.Fatalf("%q %v", b, err)
	}
}

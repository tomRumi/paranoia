package redact

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const key = "ZZ-CANARY-key-abcdef0123456789"

func TestAValueIsReplacedWherever(t *testing.T) {
	s := New(key, "oat01-SECONDtoken-xyz987654")
	in := `{"type":"tool_result","content":"PROVIDER_API_KEY=` + key + `\nCLAUDE=oat01-SECONDtoken-xyz987654 and again ` + key + `"}`
	out, n := s.Bytes([]byte(in))
	if n != 3 || strings.Contains(string(out), "CANARY") || strings.Contains(string(out), "SECONDtoken") {
		t.Fatalf("n=%d out=%s", n, out)
	}
	if !strings.Contains(string(out), "PROVIDER_API_KEY="+Mask) {
		t.Errorf("the text around a value is kept: %s", out)
	}
}

// A value with a character JSON writes differently is found inside a JSON string too.
func TestTheJSONFormOfAValueIsFoundToo(t *testing.T) {
	v := "pa\"ss\\word-with-quote-12345"
	s := New(v)
	out, n := s.Bytes([]byte(`{"x":"` + `pa\"ss\\word-with-quote-12345` + `"} and raw ` + v))
	if n != 2 || strings.Contains(string(out), "word-with-quote") {
		t.Fatalf("n=%d out=%s", n, out)
	}
}

// A short value (a placeholder such as "none") would mask ordinary words: it is not a secret worth the damage.
func TestShortAndEmptyValuesAreIgnored(t *testing.T) {
	s := New("", "none", "abc1234")
	if !s.Empty() {
		t.Fatal("values under 8 characters are not used")
	}
	out, n := s.Bytes([]byte("none none"))
	if n != 0 || string(out) != "none none" {
		t.Fatal(string(out))
	}
	var nilSet *Set
	if o, n := nilSet.Bytes([]byte("x")); n != 0 || string(o) != "x" {
		t.Fatal("a nil set passes text through")
	}
}

// A value that contains another value: the longer goes first, so no tail of it is left.
func TestTheLongerValueGoesFirst(t *testing.T) {
	s := New("abcdefgh", "abcdefghIJKLMNOP")
	out, _ := s.Bytes([]byte("x abcdefghIJKLMNOP y"))
	if string(out) != "x "+Mask+" y" {
		t.Fatal(string(out))
	}
}

func TestFileInPlaceKeepsOwnerModeAndRefusesALink(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "t.jsonl")
	os.WriteFile(f, []byte("a "+key+" b\n"), 0o640)
	os.Chmod(f, 0o640)
	s := New(key)
	n, err := s.File(f)
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	b, _ := os.ReadFile(f)
	if string(b) != "a "+Mask+" b\n" {
		t.Fatal(string(b))
	}
	if fi, _ := os.Stat(f); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode())
	}
	if n, err := s.File(f); err != nil || n != 0 {
		t.Errorf("a clean file is left alone: %d %v", n, err)
	}
	// a link out of the tree is never followed
	outside := filepath.Join(t.TempDir(), "outside.txt")
	os.WriteFile(outside, []byte(key), 0o600)
	l := filepath.Join(d, "link")
	os.Symlink(outside, l)
	if _, err := s.File(l); err == nil {
		t.Error("a symbolic link was followed")
	}
	if b, _ := os.ReadFile(outside); string(b) != key {
		t.Error("the file behind the link was changed")
	}
	// a FIFO is not a file
	p := filepath.Join(d, "fifo")
	syscall.Mkfifo(p, 0o600)
	if _, err := s.File(p); err == nil {
		t.Error("a FIFO was opened")
	}
}

func TestTreeCountsFilesAndSkipsLinks(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "a", "b"), 0o755)
	os.WriteFile(filepath.Join(d, "a", "b", "x.md"), []byte(key), 0o600)
	os.WriteFile(filepath.Join(d, "a", "y.txt"), []byte("clean"), 0o600)
	os.WriteFile(filepath.Join(d, "z.jsonl"), []byte(key+key), 0o600)
	os.Symlink(filepath.Join(d, "a"), filepath.Join(d, "loop"))
	files, hits, err := New(key).Tree(d)
	if err != nil || files != 2 || hits != 3 {
		t.Fatalf("files=%d hits=%d %v", files, hits, err)
	}
}

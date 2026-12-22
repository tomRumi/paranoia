package memory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNamespacesAreOursAndValid(t *testing.T) {
	for _, ok := range []string{"ao-shared", "ao-p-site", "ao-a-engineer"} {
		if !ValidNamespace(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "legacy", "vps-host", "owner", "factory", "pc-4a891b117e6f", "ao-", "ao-P-x", "ao--x", "ao-" + strings.Repeat("x", 40), "ao-x_y"} {
		if ValidNamespace(bad) {
			t.Errorf("%q must not be valid: only ao- names are made by this product, so an old namespace can never be written", bad)
		}
	}
	if _, err := ProjectNS("Not A Slug"); err == nil || !strings.Contains(err.Error(), "cannot make a memory namespace") {
		t.Errorf("a bad slug must be refused in words, got %v", err)
	}
	if ns, _ := ProjectNS("check"); ns != "ao-p-check" {
		t.Errorf("project namespace %q", ns)
	}
}

// The permission model of the package is TokensOf: pin it, so a change to it is a change a test shows.
func TestTokensOfEachScope(t *testing.T) {
	admin := Token{"admin", Rights{Write: true, Verify: true, Name: "owner"}}
	want := map[string][]Token{
		"project": {admin, {"run.engineer", Rights{Write: true, LearnStatus: "unverified", Name: "engineer"}}, {"run.reviewer", Rights{Write: true, LearnStatus: "unverified", Name: "reviewer"}}},
		"agent":   {admin, {"agent", Rights{Write: true, Name: "engineer"}}},
		"shared":  {admin, {"read", Rights{}}},
	}
	for scope, w := range want {
		agents := []string{"engineer", "reviewer"}
		if scope == "agent" {
			agents = agents[:1]
		}
		if got := TokensOf(scope, agents...); fmt.Sprint(got) != fmt.Sprint(w) {
			t.Errorf("%s: %+v, want %+v", scope, got, w)
		}
	}
	for _, tok := range TokensOf("project", "engineer") {
		if tok.Rights.Verify && tok.Rights.LearnStatus != "" {
			t.Errorf("%s is staged and may verify: hms refuses such a file", tok.Field)
		}
	}
}

func TestReadNotes(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "a.md"), []byte("# heading\n\n- site: the host is public\n  and has no index\n- plugin: x is off\n\nnot a note\n- last: one\n"), 0o644)
	got, err := ReadNotes(d)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"site: the host is public and has no index", "plugin: x is off", "last: one"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q", got)
	}
	os.WriteFile(filepath.Join(d, "b.md"), []byte("- "+strings.Repeat("x", 501)+"\n"), 0o644)
	if _, err := ReadNotes(d); err == nil || !strings.Contains(err.Error(), "hms keeps 500") {
		t.Errorf("a note hms would cut must be refused in words, got %v", err)
	}
	if n, err := ReadNotes(filepath.Join(d, "nothing")); err != nil || len(n) != 0 {
		t.Errorf("a missing directory has no notes: %v %v", n, err)
	}
}

// The token file is hms's version 1 form, replaced whole through a dot-named temporary file (hms skips dot names), readable by the directory's group and writable by no one else.
func TestTheTokenFile(t *testing.T) {
	d := t.TempDir()
	p := &Provisioner{Dir: d}
	dg := strings.Repeat("b", 64)
	if err := p.writeFile("ao-x", map[string]Rights{dg: TokensOf("project", "engineer")[1].Rights}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(d, "ao-x.json"))
	if want := `{"version":1,"project":"ao-x","tokens":{"` + dg + `":{"write":true,"verify":false,"learn_status":"unverified","name":"engineer"}}}`; string(b) != want {
		t.Errorf("file:\n%s\nwant\n%s", b, want)
	}
	if fi, _ := os.Stat(filepath.Join(d, "ao-x.json")); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %04o", fi.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(d, ".*")); len(left) != 0 {
		t.Errorf("a temporary file is left: %v", left)
	}
	if err := (&Provisioner{Dir: filepath.Join(d, "none")}).writeFile("ao-x", nil); err == nil || !strings.Contains(err.Error(), "was not written") {
		t.Errorf("a missing directory must be an error in words: %v", err)
	}
	if err := (&Provisioner{}).writeFile("ao-x", nil); err == nil || !strings.Contains(err.Error(), "AO_MEMORY_TOKENS_DIR") {
		t.Errorf("no directory configured must say which setting: %v", err)
	}
}

// The notes memory-rag's seed wrote came over in the export with the author "seed" (their old origin): an edited line among them is retired like the owner's own; a note of another author
// is left alone, and so is an owner note that is not a seed note. A retire that hms answers without removing the note is an error, not a silent pass.
func TestSeedRetiresTheOldSeedsLinesToo(t *testing.T) {
	notes := []Note{
		{Short: "aaaa", Kind: SeedKind, Author: "seed", Text: "memory: a newer note replaces the old one"},
		{Short: "bbbb", Kind: SeedKind, Author: "reviewer", Text: "page/x: a reviewer's note"},
		{Short: "dddd", Kind: "rule", Author: Owner, Text: "owner: a rule the owner learned by hand"},
		{Short: "cccc", Kind: SeedKind, Author: "seed", Text: "site:   the host\tis public"},
	}
	var retired []string
	keep := true // hms keeps the note: the retire answer did nothing
	call := func(tool string, args map[string]any) (string, error) {
		switch tool {
		case "retire":
			retired = append(retired, args["id"].(string))
			if !keep {
				var rest []Note
				for _, n := range notes {
					if n.Short != args["id"] {
						rest = append(rest, n)
					}
				}
				notes = rest
			}
			return "an answer", nil
		case "list_memory":
			b, _ := json.Marshal(Listing{Project: "ao-shared", Total: len(notes), Notes: notes})
			return string(b), nil
		}
		return "", nil
	}
	if _, err := Seed(call, "ao-shared", []string{"site: the host is public"}); err == nil || !strings.Contains(err.Error(), "#aaaa") {
		t.Fatalf("a retire that removed nothing must be an error naming the note: %v", err)
	}
	keep, retired = false, nil
	n, err := Seed(call, "ao-shared", []string{"site: the host is public"})
	if err != nil || n != 3 || fmt.Sprint(retired) != "[aaaa]" {
		t.Fatalf("retired %v, %d left, %v: only the old seed's edited line goes", retired, n, err)
	}
}

// The default notes are the owner's once they are sown: a later seed neither brings a retired one back nor retires one that is there.
func TestSeedLeavesTheDefaultNotesAlone(t *testing.T) {
	var notes []Note
	call := func(tool string, args map[string]any) (string, error) {
		switch tool {
		case "learn":
			for _, n := range notes {
				if n.Text == args["text"] {
					return "", nil
				}
			}
			notes = append(notes, Note{Short: fmt.Sprint("n", len(notes)), Kind: args["kind"].(string), Author: Owner, Text: args["text"].(string)})
		case "retire":
			notes = slices.DeleteFunc(notes, func(n Note) bool { return n.Short == args["id"] })
		case "list_memory":
			b, _ := json.Marshal(Listing{Total: len(notes), Notes: notes})
			return string(b), nil
		}
		return "", nil
	}
	if err := Sow(call, Shared, []string{"default rule a: x", "default rule b: y"}); err != nil {
		t.Fatal(err)
	}
	notes = notes[1:] // the owner retired the first
	if n, err := Seed(call, Shared, []string{"factory fact: z"}); err != nil || n != 2 {
		t.Fatalf("%d notes, %v", n, err)
	}
	if notes[0].Text != "default rule b: y" || notes[1].Kind != SeedKind {
		t.Fatalf("a seed changed the default notes: %+v", notes)
	}
}

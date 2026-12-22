package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// NoteMax is hms's own limit for one note (internal/store/store.go MaxNote: longer text is cut at 500 characters). A seed note longer than that is refused here, in words, instead of stored cut.
const NoteMax = 500

// ReadNotes reads the seed notes of one directory: every *.md file, each note a line that starts "- " (its continuation lines start with two spaces). The files are the curated facts of
// a project, of an agent or of the factory (docs/factory-app-backlog M4.1); a note is "<entity>: <fact>" by the convention of design 9.2.
func ReadNotes(dir string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var notes []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var cur []string
		flush := func() {
			if len(cur) > 0 {
				notes = append(notes, strings.Join(strings.Fields(strings.Join(cur, " ")), " "))
				cur = nil
			}
		}
		for _, l := range strings.Split(string(b), "\n") {
			switch {
			case strings.HasPrefix(l, "- "):
				flush()
				cur = []string{l[2:]}
			case strings.HasPrefix(l, "  ") && cur != nil:
				cur = append(cur, strings.TrimSpace(l))
			default:
				flush()
			}
		}
		flush()
		for _, n := range notes {
			if len([]rune(n)) > NoteMax {
				return nil, fmt.Errorf("%s: a note is %d characters, hms keeps %d: %.60s...", f, len([]rune(n)), NoteMax, n)
			}
		}
	}
	return notes, nil
}

// Call runs one hms tool as the admin token of a namespace: the broker's admin socket in production (broker.AdminClient.MemoryCall), a Client in a test.
type Call func(tool string, args map[string]any) (string, error)

// SeedKind marks a note the seed wrote. SeedAuthors are the authors such a note can carry: the owner (the admin token Seed learns with) and "seed", the origin memory-rag's seed gave its
// notes (cmd/ao/memory.go at fa70cc1), which the one-off move to hms kept as the author. A run's token learns under its agent's name, so a run's note is never one.
const SeedKind = "seed:fact"

// DefaultKind marks a default note: working rules and lessons that ship as a starting point (seed/shared/defaults) and are no part of the app. They are added once (cmd/ao sowDefaults);
// from then on they are the owner's: Seed never touches one, so a note the owner retired stays away.
const DefaultKind = "default:note"

var SeedAuthors = []string{Owner, "seed"}

// Seed makes a namespace's seed notes the given ones and returns how many active notes it holds afterwards, read back with list_memory, not the number sent. It learns each note as the
// admin token (active, author Owner; learn is idempotent on the text, so seeding again changes nothing) and then retires every seed note whose text is no longer among them: hms keeps a
// note per text and never replaces one by its entity, so an edited seed line would otherwise stay active beside its new text. A retired note's text stays in hms's git history.
func Seed(call Call, ns string, notes []string) (int, error) {
	want := map[string]bool{}
	for _, n := range notes {
		if _, err := call("learn", map[string]any{"text": n, "kind": SeedKind, "project": ns}); err != nil {
			return 0, err
		}
		want[strings.Join(strings.Fields(n), " ")] = true
	}
	l, err := listAll(call, ns, "active")
	if err != nil {
		return 0, err
	}
	stale := map[string]string{} // short id -> hms's answer to its retire
	for _, n := range l.Notes {
		if n.Kind == SeedKind && slices.Contains(SeedAuthors, n.Author) && !want[strings.Join(strings.Fields(n.Text), " ")] {
			if stale[n.Short], err = call("retire", map[string]any{"id": n.Short, "project": ns, "reason": "no longer in the seed files"}); err != nil {
				return 0, err
			}
		}
	}
	if l, err = listAll(call, ns, "active"); err != nil {
		return 0, err
	}
	for _, n := range l.Notes {
		if ans, ok := stale[n.Short]; ok {
			return 0, fmt.Errorf("seed note #%s left the seed files and is still active in %s: %s", n.Short, ns, ans)
		}
	}
	return l.Total, nil
}

// Sow learns the default notes into a namespace, once (the caller holds the record that it was done). Learn is idempotent on the text, so a sowing that broke off is run again whole.
func Sow(call Call, ns string, notes []string) error {
	for _, n := range notes {
		if _, err := call("learn", map[string]any{"text": n, "kind": DefaultKind, "project": ns}); err != nil {
			return err
		}
	}
	return nil
}

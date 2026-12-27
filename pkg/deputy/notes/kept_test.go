package notes_test

import (
	"context"
	"slices"
	"testing"
)

// A kept note of a project's memory is passed on once, with the service's answer, to be verified; a retire and a note of an agent's own notebook are not.
func TestAKeptProjectNoteIsPassedOnToBeVerified(t *testing.T) {
	r := newRig(t)
	var kept []string
	r.loop.Kept = func(_ context.Context, slug, answer string) error {
		kept = append(kept, slug+" "+answer)
		return nil
	}
	project := r.note("learn", `{"text":"a project fact"}`)
	retire := r.note("retire", `{"id":"ab12cd34"}`)
	r.note("learn", `{"text":"my own"}`)
	r.exec(`UPDATE ao.proposals SET name='project_memory' WHERE id IN ($1,$2)`, project, retire)
	r.pass(3)
	want := []string{r.str(`SELECT slug FROM ao.projects WHERE kind='system'`) + " stored"}
	if len(r.sent) != 3 || !slices.Equal(kept, want) {
		t.Fatalf("sent %q, passed on %q, want %q", r.sent, kept, want)
	}
}

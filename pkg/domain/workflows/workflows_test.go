package workflows

import (
	"errors"
	"testing"

	"agent_orchestrator/pkg/graph"
)

func TestNewName(t *testing.T) {
	for _, c := range []struct{ slug, name, wantSlug, wantName string }{
		{"", "My Flow 2", "my-flow-2", "My Flow 2"},
		{" abc ", "", "abc", "abc"},
		{"ab", "Named", "ab", "Named"},
	} {
		s, n, err := NewName(c.slug, c.name)
		if err != nil || s != c.wantSlug || n != c.wantName {
			t.Errorf("%q/%q: %q %q %v", c.slug, c.name, s, n, err)
		}
	}
	for _, bad := range []string{"a", "-ab", "A_b", "project-x", "x/y"} {
		if _, _, err := NewName(bad, ""); err == nil {
			t.Errorf("%q accepted", bad)
		} else if !errors.As(err, new(Refusal)) {
			t.Errorf("%q: %T", bad, err)
		}
	}
	if _, _, err := NewName("", "!!"); err == nil {
		t.Error("a name with no letters made a slug")
	}
}

func TestEmptyGraphIsOneCanonicalForm(t *testing.T) {
	g, err := graph.Parse([]byte(EmptyGraph))
	if err != nil {
		t.Fatal(err)
	}
	b1, g2, err := Canonical(g)
	if err != nil {
		t.Fatal(err)
	}
	b2, _, _ := Canonical(g2)
	if string(b1) != string(b2) {
		t.Fatal("the canonical form changes when written again")
	}
}

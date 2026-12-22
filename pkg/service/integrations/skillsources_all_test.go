package integrations_test

import (
	"slices"
	"strings"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
)

func names(rs []domain.ResolvedSkill) []string {
	var out []string
	for _, r := range rs {
		out = append(out, domain.QualifiedSkill(r.Source, r.Name))
	}
	return out
}

// A source whose switch is on gives every skill it holds at its commit, besides the listed ones, each once; a source whose switch is off adds nothing.
func TestSkillSourcesAllSkillsOfSwitchedOnSources(t *testing.T) {
	_, svc, _, _, _ := newSources(t)
	if _, err := svc.Add(ctx, 1, "team", "https://git.example.test/team/skills.git", "main", ""); err != nil {
		t.Fatal(err)
	}
	got, err := svc.ResolveAll(ctx, nil, []string{"local"})
	if err != nil || !slices.Equal(names(got), []string{"alpha", "sw-dev"}) || got[0].Commit != cLocal {
		t.Fatalf("local on, nothing listed: %v %+v", err, got)
	}
	got, err = svc.ResolveAll(ctx, []string{"team/review", "alpha"}, []string{"local", "team"})
	if err != nil || !slices.Equal(names(got), []string{"team/review", "alpha", "sw-dev", "team/beta"}) || got[0].Commit != cTeam1 {
		t.Fatalf("listed first, then the sources' skills, each once: %v %v", err, names(got))
	}
	if got, err = svc.ResolveAll(ctx, []string{"alpha"}, nil); err != nil || len(got) != 1 {
		t.Fatalf("no source on: %v %v", err, names(got))
	}
}

// A switched-on source gives only what is not given yet: a listed skill keeps its name and the source's skill of that name is left out (the library holds copies of the
// local skills the roles list); between two switched-on sources the first in order (local first) gives it. Nothing is refused for it.
func TestSkillSourcesAllSkillsGiveWhatIsNotGivenYet(t *testing.T) {
	_, svc, fs, _, _ := newSources(t)
	fs.commits[cLocal]["review"] = "local review"
	if _, err := svc.Add(ctx, 1, "team", "https://git.example.test/team/skills.git", "main", ""); err != nil {
		t.Fatal(err)
	}
	got, err := svc.ResolveAll(ctx, nil, []string{"local", "team"})
	if err != nil || !slices.Contains(names(got), "review") || slices.Contains(names(got), "team/review") {
		t.Fatalf("two switched-on sources with one name: the first gives it: %v %v", err, names(got))
	}
	if got, err = svc.ResolveAll(ctx, []string{"team/review"}, []string{"local"}); err != nil || !slices.Contains(names(got), "team/review") || slices.Contains(names(got), "review") {
		t.Fatalf("a listed skill keeps its name against a source's: %v %v", err, names(got))
	}
}

// The switch is saved with a history row naming who and what; a source that is not there is a 404; saving the state it has records nothing.
func TestSkillSourcesSetAllSkillsKeepsHistory(t *testing.T) {
	s, svc, _, _, _ := newSources(t)
	if err := svc.SetAllSkills(ctx, 1, "local", true); err != nil {
		t.Fatal(err)
	}
	g, _ := svc.Get(ctx, "local")
	h, _ := s.Read().History().Recent(ctx, 1)
	if !g.Source.AllSkills || len(h) != 1 || h[0].Action != "skillsource.all_skills" || !strings.Contains(h[0].Summary, "every run gets all its skills") || h[0].Link != "/integrations/skills/local" {
		t.Fatalf("on: %+v %+v", g.Source, h)
	}
	if err := svc.SetAllSkills(ctx, 1, "local", true); err != nil {
		t.Fatal(err)
	}
	if h, _ := s.Read().History().Recent(ctx, 5); len(h) != 1 {
		t.Fatalf("no change, no row: %+v", h)
	}
	if err := svc.SetAllSkills(ctx, 1, "nope", true); code(err) != 404 {
		t.Fatalf("missing source: %v", err)
	}
}

package setup_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

// Journey 4, step 4.4b: an agent's Config page has a Skills field (the skills its role always needs, design v3 D-1: agent_versions.skills). Saving it makes a new version; a name that
// is not source/skill is refused in words; a skill no source has is saved (the plan page and the run say so); a save that does not post the field keeps the skills.
func TestTheConfigPageHasASkillsFieldThatSavesTheRoleSkills(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	cur := func() string {
		var m string
		s.pool.QueryRow(context.Background(), `SELECT array_to_string(av.skills, ',') FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name='engineer'`).Scan(&m)
		return m
	}
	form := func(skills ...string) url.Values {
		v := url.Values{"provider": {"anthropic-max"}, "model": {"claude-sonnet-5-5"}, "harness": {"claude"}, "effort": {"low"}, "max_turns": {"40"}}
		if len(skills) > 0 {
			v.Set("skills", skills[0])
		}
		return v
	}
	_, page := s.get(boss, "/agents/engineer/config")
	if !strings.Contains(page, `id="skills"`) || !strings.Contains(page, `name="skills"`) {
		t.Fatalf("the Config page has no Skills field:\n%s", page)
	}
	before := cur()
	if code, body := s.post(boss, "/agents/engineer/config", form("team/audit, no-such-source/no-such-skill")); code != 303 {
		t.Fatalf("a skill list is saved: %d\n%s", code, body)
	}
	if got := cur(); !strings.Contains(got, "team/audit") || !strings.Contains(got, "no-such-source/no-such-skill") {
		t.Fatalf("the skills were not saved: %q", got)
	}
	if _, page = s.get(boss, "/agents/engineer/config"); !strings.Contains(page, "team/audit, no-such-source/no-such-skill") {
		t.Errorf("the field does not show the saved skills:\n%s", page)
	}
	if code, _ := s.post(boss, "/agents/engineer/config", form()); code != 303 || !strings.Contains(cur(), "team/audit") {
		t.Fatalf("a save that does not post the field must keep the skills: %d %q", code, cur())
	}
	n := s.count(`SELECT count(*) FROM ao.agent_versions`)
	if code, body := s.post(boss, "/agents/engineer/config", form("not a skill name!")); code != 422 || !strings.Contains(body, "skill") || s.count(`SELECT count(*) FROM ao.agent_versions`) != n {
		t.Fatalf("a bad name is refused in words and nothing is written: %d\n%s", code, body)
	}
	if code, _ := s.post(boss, "/agents/engineer/config", form("")); code != 303 || cur() != "" {
		t.Fatalf("an empty field takes the skills away (was %q): %d %q", before, code, cur())
	}
}

package integrations_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

// The switch "Every run gets all its skills" is on each source's box (the owner's form, a member's words), saves with a history row and shows as set; the page no longer says that
// every run is given the local skills, which only the listed ones are.
func TestSkillSourcesEveryRunGetsAllItsSkillsSwitch(t *testing.T) {
	s := newSite(t)
	boss, guest := s.login(t, "boss"), s.login(t, "guest")
	page := s.get(t, boss, "/integrations/skills")
	local := card(page, "local")
	if !strings.Contains(local, "data-all-skills") || !strings.Contains(local, "Every run gets all its skills") || strings.Contains(local, " checked>") ||
		!strings.Contains(local, "Agents and projects need not list them; a skill added to the source is in runs after its next fetch.") {
		t.Fatalf("the local card has the switch, off:\n%s", local)
	}
	if strings.Contains(page, "every run is given them at /skills") || !strings.Contains(page, `every skill of a source whose "Every run gets all its skills" is on`) {
		t.Fatalf("the page says what is true:\n%s", page)
	}
	if code, _, loc := s.send(t, boss, "POST", "/integrations/skills/all", url.Values{"name": {"local"}, "all": {"1"}}, true); code != 303 || loc != "/integrations/skills?done=all_on" {
		t.Fatalf("save: %d %s", code, loc)
	}
	if local = card(s.get(t, boss, "/integrations/skills?done=all_on"), "local"); !strings.Contains(local, " checked>") {
		t.Fatalf("the switch shows as on:\n%s", local)
	}
	if h, _ := s.uow.Read().History().Recent(context.Background(), 1); len(h) != 1 || h[0].Action != "skillsource.all_skills" || !strings.Contains(h[0].Summary, "local") || !strings.Contains(h[0].Summary, "on") {
		t.Fatalf("history: %+v", h)
	}
	if gl := card(s.get(t, guest, "/integrations/skills"), "local"); strings.Contains(gl, `action="/integrations/skills/all"`) || !strings.Contains(gl, "Every run gets all its skills:</span> on") {
		t.Fatalf("a member sees the state, no form:\n%s", gl)
	}
	if code, _, _ := s.send(t, boss, "POST", "/integrations/skills/all", url.Values{"name": {"local"}}, true); code != 303 {
		t.Fatalf("off: %d", code)
	}
	if local = card(s.get(t, boss, "/integrations/skills"), "local"); strings.Contains(local, " checked>") {
		t.Fatalf("off again:\n%s", local)
	}
	if code, _, _ := s.send(t, guest, "POST", "/integrations/skills/all", url.Values{"name": {"local"}, "all": {"1"}}, true); code != 403 {
		t.Errorf("a member's save: %d", code)
	}
	if code, _, _ := s.send(t, boss, "POST", "/integrations/skills/all", url.Values{"name": {"nope"}, "all": {"1"}}, true); code != 404 {
		t.Errorf("a source that is not there: %d", code)
	}
}

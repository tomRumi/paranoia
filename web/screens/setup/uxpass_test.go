package setup_test

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

// UX pass 2026-11-23, B1: a harness that is not proven is not a dead end. The line says what it means and what to do, with a link to the page that does it: Update Paranoia (a release whose
// proof passed) or another harness on an agent's Config.
func TestAnUnprovenHarnessSaysWhatItMeansAndWhatToDo(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if _, err := s.pool.Exec(context.Background(), `UPDATE ao.harness_versions SET contract_ok_at=NULL WHERE name='pi'`); err != nil {
		t.Fatal(err)
	}
	_, page := s.get(boss, "/setup")
	i := strings.Index(page, `id="setup-harnesses"`)
	box := page[i:]
	box = box[:strings.Index(box, `id="setup-envs"`)]
	for _, want := range []string{"agents cannot use it", "release whose proof passed", `href="/settings/deploy"`, `href="/agents"`} {
		if !strings.Contains(box, want) {
			t.Errorf("the unproven harness line lacks %q:\n%s", want, box)
		}
	} // the reason is a sentence: it takes its own line in the row (.sr.wrap > .why), so the harness name beside it keeps its width (run p: the name box was 0 px at 1440)
	for _, want := range []string{`<div class="sr wrap">`, `<span class="xs why">This release ships it unproven`} {
		if !strings.Contains(box, want) {
			t.Errorf("the unproven harness row lacks %q (its reason squeezes the name):\n%s", want, box)
		}
	}
}

func title(page string) (h1, crumbs string) {
	if m := regexp.MustCompile(`<h1[^>]*>(.*?)</h1>`).FindStringSubmatch(page); m != nil {
		h1 = m[1]
	}
	if m := regexp.MustCompile(`(?s)<div class="crumbs">(.*?)</div>`).FindStringSubmatch(page); m != nil {
		crumbs = regexp.MustCompile(`<[^>]+>`).ReplaceAllString(m[1], " ")
		crumbs = strings.Join(strings.Fields(crumbs), " ")
	}
	return
}

// should-fix 3: one name per page. The sidebar item Agents opens a page titled Agents, and an agent's pages hang under Agents; Environments the same; a project's settings hang under
// Projects like its other tabs. Setup stays the name of /setup.
func TestEachPageHasOneName(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	for _, c := range []struct{ path, h1, crumbs string }{
		{"/setup", "Setup", "Setup"},
		{"/agents", "Agents", "Agents"},
		{"/agents/engineer/config", "engineer", "Agents engineer Settings"},
		{"/agents/engineer/instructions", "engineer", "Agents engineer Instructions"},
		{"/projects/" + s.firstProject() + "/settings", "", "Projects " + s.firstProject() + " Settings"},
	} {
		_, page := s.get(boss, c.path)
		h1, crumbs := title(page)
		if c.h1 != "" && !strings.HasPrefix(h1, c.h1) {
			t.Errorf("%s: the title is %q, want %q", c.path, h1, c.h1)
		}
		if !strings.HasPrefix(crumbs, c.crumbs) {
			t.Errorf("%s: the breadcrumb is %q, want %q", c.path, crumbs, c.crumbs)
		}
	}
}

func (s *site) firstProject() (slug string) {
	s.pool.QueryRow(context.Background(), `SELECT slug FROM ao.projects ORDER BY id LIMIT 1`).Scan(&slug)
	return
}

// should-fix 9: a hint is not part of its label. The label names the field; the hint is its own line.
func TestTheHarnessHintIsOnItsOwnLine(t *testing.T) {
	s := newSite(t)
	_, page := s.get(s.client("boss"), "/agents/engineer/config")
	m := regexp.MustCompile(`(?s)<label[^>]*for="harness"[^>]*>(.*?)</label>`).FindStringSubmatch(page)
	if m == nil || strings.Contains(m[1], "<span") || strings.TrimSpace(m[1]) != "Harness" {
		t.Fatalf("the Harness label carries its hint: %v", m)
	}
	if !strings.Contains(page, "Follows the provider") {
		t.Errorf("the hint is gone")
	}
}

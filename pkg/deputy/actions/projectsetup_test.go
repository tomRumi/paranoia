package actions_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const setupSkill = "../../../seed/shared/skills/project-setup/SKILL.md"

// pages is what web/ holds: every route and every template.
func pages(t *testing.T) string {
	var all strings.Builder
	if err := filepath.WalkDir("../../../web", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, "_test.go") || !strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, ".html") {
			return err
		}
		b, err := os.ReadFile(p)
		all.Write(b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return all.String()
}

// The skill project-setup names actions and pages: each must be one the product has. It stays short, and names no project, host or person.
func TestTheSetupSkillNamesOnlyWhatIsThere(t *testing.T) {
	b, err := os.ReadFile(setupSkill)
	if err != nil {
		t.Fatal(err)
	}
	text, web := string(b), pages(t)
	g, _, _ := gateway(&rec{})
	known := map[string]bool{"file_proposal": true} // a tool of the deputy-owner's own server, not an action
	for _, a := range g.Actions {
		known[a.Name] = true
	}
	for _, w := range regexp.MustCompile(`\b[a-z]+(?:_[a-z]+)+\b`).FindAllString(text, -1) {
		if !known[w] {
			t.Errorf("the skill names %s, which is no action", w)
		}
	}
	paths := regexp.MustCompile(`(?:^|[\s(])(/(?:settings|projects|board|integrations|skills)[a-zA-Z/{}]*)`).FindAllStringSubmatch(text, -1)
	if len(paths) == 0 {
		t.Error("the skill links no page")
	}
	for _, m := range paths {
		if route := strings.ReplaceAll(m[1], "SLUG", "{slug}"); !strings.Contains(web, `"GET `+route+`"`) {
			t.Errorf("the skill links %s, which is no page", m[1])
		}
	}
	for _, label := range []string{"What each run gets", "Who may move what", "Credentials", "Resources"} {
		if !strings.Contains(text, label) || !strings.Contains(web, label) {
			t.Errorf("the label %q: in the skill and on a page?", label)
		}
	}
	if n := strings.Count(text, "\n"); n >= 200 {
		t.Errorf("%d lines, under 200 wanted", n)
	}
	if m := regexp.MustCompile(`(?i)https?://|\b[\w-]+\.(?:com|org|net|hu|io)\b|webshop|\btom\b`).FindString(text); m != "" {
		t.Errorf("the skill names a project, host or person: %q", m)
	}
}

// The card-or-action rule is in the deputy-owner's instructions, with the page of the switches.
func TestTheDeputyIsToldToActRatherThanFileACard(t *testing.T) {
	b, err := os.ReadFile("../../../seed/agents/deputy-owner/instructions.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"A card is something that changes the product itself.", "/settings/deputy", "do not file a card instead", "project-setup"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the instructions do not say %q", want)
		}
	}
}

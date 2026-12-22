package integrations_test

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
)

// label is the inner HTML of the label of a field.
func label(page, id string) (string, bool) {
	m := regexp.MustCompile(`(?s)<label[^>]*for="` + id + `"[^>]*>(.*?)</label>`).FindStringSubmatch(page)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// UX pass 2026-11-23, B1: a harness that is not proven on this box is not a dead end. The line says what it means and what to do, each with its page.
func TestAnUnprovenHarnessOnAProviderSaysWhatToDo(t *testing.T) {
	s := newProvSite(t)
	s.harness("pi", "1.5.0", `["anthropic_oauth"]`, false)
	c := s.login(t, "boss")
	s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"claude"}, "auth": {"anthropic_oauth"}, "key": {maxToken}}, true)
	page := owner(s.get(t, c, "/integrations/providers/claude-max"))
	i := strings.Index(page, "data-pairs")
	if i < 0 {
		t.Fatalf("no harness line:\n%s", page)
	}
	line := page[i : i+strings.Index(page[i:], "</div>")]
	for _, want := range []string{"pi 1.5.0", "not proven", "agents cannot use it", "release whose proof passed", `href="/settings/deploy"`, `href="/agents"`} {
		if !strings.Contains(line, want) {
			t.Errorf("the harness line lacks %q: %s", want, line)
		}
	}
	if strings.Contains(line, "until it is") {
		t.Errorf("the dead-end wording is still there: %s", line)
	}
}

// should-fix 4: "slot" is a word the owner is never told. A workflow step is what asks for a tool server.
func TestToolServerPagesSayWorkflowStepNotSlot(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"notes"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "sign_in": {"none"}}, true)
	word := regexp.MustCompile(`(?i)\bslots?\b`)
	for _, path := range []string{"/integrations/tools", "/integrations/tools/notes", "/integrations/tools/new"} {
		page := owner(s.get(t, boss, path))
		page = regexp.MustCompile(`(?s)<(script|style)[^>]*>.*?</(script|style)>`).ReplaceAllString(page, "")
		if m := word.FindStringIndex(page); m != nil {
			t.Errorf("%s says %q: ...%s...", path, page[m[0]:m[1]], page[max(0, m[0]-60):min(len(page), m[1]+60)])
		}
	}
}

// should-fix 5: the help of a tool server says where the tools appear, and it is where they do: below.
func TestToolServerHelpPointsWhereTheToolsAre(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"notes"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "sign_in": {"none"}}, true)
	page := s.get(t, boss, "/integrations/tools/notes")
	if strings.Contains(page, "appear above") || !strings.Contains(page, "appear below to be classed") {
		t.Errorf("the help sends the owner the wrong way:\n%s", page)
	}
}

// should-fix 6: a failed check is said once. The banner says it with its fix button; the line of the last check only points to it.
func TestAFailedProviderCheckIsSaidOnce(t *testing.T) {
	s := newProvSite(t)
	s.b.fail = &domain.CheckAnswer{OK: false, Text: "OpenRouter refused the key (HTTP 401: Missing Authentication header)."}
	c := s.login(t, "boss")
	_, _, loc := s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"claude"}, "auth": {"anthropic_oauth"}, "key": {maxToken}}, true)
	read := owner(s.get(t, c, loc))
	if n := strings.Count(read, "did not accept the key"); n != 1 {
		t.Errorf("the failure is said %d times:\n%s", n, read)
	}
	if n := strings.Count(read, "data-fix"); n != 1 {
		t.Errorf("the failure carries %d fix buttons:\n%s", n, read)
	}
	if !strings.Contains(read, "as said above") {
		t.Errorf("the last-check line does not point to the banner:\n%s", read)
	}
	// opened later, with no banner: the line says it in full, once
	later := owner(s.get(t, c, "/integrations/providers/claude-max"))
	if n := strings.Count(later, "did not accept the key"); n != 1 || strings.Contains(later, "as said above") {
		t.Errorf("the line of the last check, opened on its own:\n%s", later)
	}
}

// should-fix 7: Credentials has its primary action in the page head; the managed link looks like a link; the filter names what it filters.
func TestCredentialsHasAnAddButtonInTheHead(t *testing.T) {
	s := newSite(t)
	c := s.login(t, "boss")
	if err := s.uow.Do(context.Background(), func(ctx context.Context, r domain.Repos) error {
		_, err := r.Credentials().Declare(ctx, 1, []domain.Credential{{Name: "memory/ao-p-demo/admin", Class: domain.ClassTool, Vault: domain.VaultRef{Mount: "agent_orchestrator", Path: "memory/ao-p-demo", Field: "admin"}}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	page := s.get(t, c, "/integrations/credentials")
	head := page[strings.Index(page, "<h1>"):strings.Index(page, `id="cred-classes"`)]
	if !regexp.MustCompile(`<a class="btn d"[^>]*href="/integrations/credentials\?add=1#cred-add"[^>]*>Add a credential</a>`).MatchString(head) {
		t.Errorf("no Add a credential button in the page head:\n%s", head)
	}
	if !regexp.MustCompile(`<a class="link"[^>]*id="cred-show-managed"|<a [^>]*id="cred-show-managed"[^>]*class="link"`).MatchString(page) {
		t.Errorf("the managed credentials link does not look like a link")
	}
	if strings.Contains(page, `for="f-class">Class<`) || !strings.Contains(page, `for="f-class">Who reads it<`) {
		t.Errorf("the filter is not named for what it filters")
	}
	if strings.Contains(page, `id="cred-add" open`) {
		t.Errorf("the form is open before the button is used")
	}
	if p := s.get(t, c, "/integrations/credentials?add=1"); !strings.Contains(p, `id="cred-add" open`) {
		t.Errorf("the button does not open the form")
	}
}

// should-fix 8: the skill source's add control is a button.
func TestAddASkillSourceLooksLikeAButton(t *testing.T) {
	s := newSite(t)
	page := s.get(t, s.login(t, "boss"), "/integrations/skills")
	i := strings.Index(page, `id="src-add"`)
	if i < 0 || !regexp.MustCompile(`<summary class="btn d">Add a source</summary>`).MatchString(page[i:]) {
		t.Errorf("Add a source is a bare heading:\n%s", page[max(i, 0):])
	}
}

// should-fix 9: a hint is not part of its label.
func TestHintsAreNotInsideLabels(t *testing.T) {
	ps := newProvSite(t)
	c := ps.login(t, "boss")
	form := ps.get(t, c, "/integrations/providers/new?module=claude")
	tools := newSite(t)
	boss := tools.login(t, "boss")
	newTool := tools.get(t, boss, "/integrations/tools/new")
	for _, f := range []struct{ page, id, want string }{
		{form, "p-name", "Name"}, {form, "p-key", "Key or token"}, {newTool, "t-name", "Name"},
	} {
		got, ok := label(f.page, f.id)
		if !ok || strings.TrimSpace(got) != f.want {
			t.Errorf("the label of %s is %q, want %q alone", f.id, got, f.want)
		}
	}
	for _, hint := range []string{"Write-only: never shown again", "lower-case letters, digits and single hyphens"} {
		if !strings.Contains(form, hint) {
			t.Errorf("the hint %q is gone", hint)
		}
	}
}

package integrations_test

import (
	"regexp"
	"strings"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
)

// the raw things the journey's red list met (journeys-2026-11-20.md): none may reach the owner as the answer of a Check.
var rawish = regexp.MustCompile(`(?i)\bHTTP\b|\b[1-5]\d\d\b|dial tcp|connection refused|remote:|Authentication failed|://|127\.0\.0\.1|\bexit status`)

func plainOnly(t *testing.T, what string, c domain.Check, class domain.Class, detail string) {
	t.Helper()
	if c.OK || c.Class != class || !strings.Contains(c.Detail, detail) {
		t.Errorf("%s: want a red check of class %q holding %q as its detail: %+v", what, class, detail, c)
	}
	if rawish.MatchString(c.Text) || len(strings.Fields(c.Text)) < 8 {
		t.Errorf("%s: the owner reads %q", what, c.Text)
	}
}

// 2.2: a provider whose key the module says was refused with an HTTP status.
func TestAProviderChecksRedInPlainWords(t *testing.T) {
	_, _, b, p := newProviders(t)
	b.checkOK, b.checkText = false, "OpenRouter refused the key (HTTP 401: Missing Authentication header)."
	got, err := p.Add(ctx, 1, "claude", "", "mine", "sk-an"+"t-oat01-secret-token")
	if err != nil {
		t.Fatal(err)
	}
	plainOnly(t, "provider", got.Check, domain.ClassAuth, "HTTP 401")
}

// 2.7: a tool server nobody answers on.
func TestAToolServerChecksRedInPlainWords(t *testing.T) {
	s, svc, _, ch := newTools(t)
	s.PutProject("demo")
	if err := svc.Save(ctx, 1, httpServer("site", "", domain.Scope{Project: "demo"}), true); err != nil {
		t.Fatal(err)
	}
	ch.problem = `site does not answer (calling "initialize": rejected by transport: dial tcp 127.0.0.1:9: connect: connection refused).`
	c, err := svc.Check(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	plainOnly(t, "tool server", c.Check, domain.ClassUnreachable, "connection refused")
	if g, _ := svc.Get(ctx, "site"); g.LastCheck.Text != c.Check.Text || g.LastCheck.Class != domain.ClassUnreachable || g.LastCheck.Detail != c.Check.Detail {
		t.Fatalf("the class and the detail are kept with the check: %+v", g.LastCheck)
	}
	ch.class, ch.problem = "auth", "site refused the credential (401)."
	if c, _ := svc.Check(ctx, "site"); c.Check.Class != domain.ClassAuth {
		t.Fatalf("the broker's class is believed: %+v", c.Check)
	}
}

// 2.10: a code host whose token the module says was refused, and one that cannot be reached.
func TestACodeHostChecksRedInPlainWords(t *testing.T) {
	_, _, b, svc := newHosts(t)
	b.check = domain.HostCheckAnswer{OK: false, Problems: []string{"Forgejo refused the token (401): it is not a token of this instance, or it was deleted"}}
	got, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "bad"})
	if err != nil {
		t.Fatal(err)
	}
	plainOnly(t, "code host", got.Check, domain.ClassAuth, "(401)")
	b.check = domain.HostCheckAnswer{OK: false, Class: "unreachable", Text: "the instance did not answer its version: HTTP 0"}
	c, _ := svc.Check(ctx, "forgejo")
	plainOnly(t, "code host", c, domain.ClassUnreachable, "HTTP 0")
}

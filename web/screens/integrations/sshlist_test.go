package integrations_test

// The SSH server's list of allowed commands on the form (PAR-222). Run: testdb go test ./web/screens/integrations/ -run AllowedCommands

import (
	"html"
	"net/url"
	"slices"
	"strings"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
)

func TestAllowedCommandsOnTheToolServerForm(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.declare(t, "ops-key", "", domain.ClassBroker, "private_key", "known_hosts")
	form := func(extra ...string) url.Values {
		v := url.Values{"name": {"hosts"}, "transport": {"ssh"}, "broker_cred": {"credentials/ops-key/private_key"}}
		for i := 0; i < len(extra); i += 2 {
			v.Set(extra[i], extra[i+1])
		}
		return v
	}
	post := func(v url.Values) (int, string) {
		code, body, _ := s.send(t, boss, "POST", "/integrations/tools", v, true)
		return code, html.UnescapeString(body)
	}
	list := func() []string { return server(t, s, "hosts").Commands }

	for _, box := range []string{"", " \r\n "} {
		if code, body := post(form("new", "1", "commands_mode", "only", "commands", box)); code != 422 || !strings.Contains(body, "An empty list does not mean any command") {
			t.Fatalf("an empty list: %d %s", code, body)
		}
	}
	if code, body := post(form("new", "1", "commands_mode", "only", "commands", "uptime\r\n\r\ntail -n {number} {file under /var/log}\r\n")); code != 303 {
		t.Fatalf("add: %d %s", code, body)
	}
	want := []string{"uptime", "tail -n {number} {file under /var/log}"}
	if !slices.Equal(list(), want) {
		t.Fatalf("stored %q", list())
	}
	page := s.get(t, boss, "/integrations/tools/hosts")
	for _, w := range []string{`id="t-commands-only" checked`, "tail -n {number} {file under /var/log}", "Use an SSH user with read-only rights", "open only the intended user", "a database user that may only read", "Never give it to a program", "sh, bash, dash, ksh or zsh"} {
		if !strings.Contains(html.UnescapeString(page), w) {
			t.Fatalf("the page lacks %q:\n%s", w, page)
		}
	}
	if code, body := post(form("commands_mode", "only", "commands", "cat x | sh")); code != 422 || !strings.Contains(body, "script on the host") || !slices.Equal(list(), want) {
		t.Fatalf("a line with a pipe: %d %q %s", code, list(), body)
	}
	if code, body := post(form("commands_mode", "only", "commands", "")); code != 422 || !slices.Equal(list(), want) {
		t.Fatalf("emptied: %d %q %s", code, list(), body)
	}
	// a post that does not say which keeps the list
	if code, body := post(form()); code != 303 || !slices.Equal(list(), want) {
		t.Fatalf("a save without the choice: %d %q %s", code, list(), body)
	}

	// back to any command while run is classed read asks for a yes
	s.seen("hosts", "run")
	if code, body := post(form("commands_mode", "only", "commands", strings.Join(want, "\n"), "class.run", "read")); code != 303 {
		t.Fatalf("class run read: %d %s", code, body)
	}
	code, body := post(form("commands_mode", "any", "class.run", "read"))
	if code != 409 || !strings.Contains(body, `id="t-confirm-any"`) || !slices.Equal(list(), want) {
		t.Fatalf("any command without the yes: %d %q %s", code, list(), body)
	}
	if code, body := post(form("commands_mode", "any", "class.run", "read", "confirm_any", "on")); code != 303 || len(list()) != 0 {
		t.Fatalf("with the yes: %d %q %s", code, list(), body)
	}
	if c := server(t, s, "hosts").Classes["run"]; c != "read" {
		t.Fatalf("the class became %q", c)
	}
	// classing run as write in the same save needs no yes
	if code, body := post(form("commands_mode", "only", "commands", "uptime", "class.run", "read")); code != 303 {
		t.Fatalf("set: %d %s", code, body)
	}
	if code, body := post(form("commands_mode", "any", "class.run", "write")); code != 303 || len(list()) != 0 {
		t.Fatalf("with run classed write: %d %q %s", code, list(), body)
	}
}

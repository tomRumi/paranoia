package integrations

import (
	"errors"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// The domain's rule of a server (design M3 §7.1): HTTP, stdio, token, basic, template, scope.
func TestToolServerValidate(t *testing.T) {
	http := ToolServer{Name: "notes", Transport: TransportHTTP, URL: "http://127.0.0.1:8321/mcp", Auth: ToolAuth{Kind: SignInNone}}
	stdio := ToolServer{Name: "browser", Transport: TransportStdio, Command: []string{"npx", "@playwright/mcp"}}
	tok := http
	tok.Auth = ToolAuth{Kind: SignInToken, Cred: "notes-token"}
	basic := http
	basic.Auth = ToolAuth{Kind: SignInBasic, Cred: "pw", User: "user"}
	tpl := http
	tpl.Auth = ToolAuth{Kind: SignInTemplate, Path: "agent_orchestrator/memory/ao-p-{project}", Field: "run.{agent}"}
	every := tpl
	every.AllRuns = true
	for _, ok := range []ToolServer{http, stdio, tok, basic, tpl, every} {
		if err := ok.Validate(); err != nil {
			t.Errorf("%s (%s, %s): %v", ok.Name, ok.Transport, ok.Auth.Kind, err)
		}
	}
	edit := func(s ToolServer, f func(*ToolServer)) ToolServer { f(&s); return s }
	for _, c := range []struct {
		why string
		s   ToolServer
		say string
	}{
		{"a name with a space", edit(http, func(s *ToolServer) { s.Name = "my notes" }), "lower case"},
		{"the factory's name", edit(http, func(s *ToolServer) { s.Name = "factory" }), "taken"},
		{"the page's own word", edit(http, func(s *ToolServer) { s.Name = "new" }), "taken"},
		{"no kind", edit(http, func(s *ToolServer) { s.Transport = "" }), "kind of server"},
		{"a file address", edit(http, func(s *ToolServer) { s.URL = "file:///etc/passwd" }), "http://"},
		{"an HTTP server with a command", edit(http, func(s *ToolServer) { s.Command = []string{"x"} }), "not a command"},
		{"stdio without a command", edit(stdio, func(s *ToolServer) { s.Command = nil }), "needs its command"},
		{"stdio with an empty argument", edit(stdio, func(s *ToolServer) { s.Command = []string{"npx", " "} }), "empty or broken"},
		{"stdio with an address", edit(stdio, func(s *ToolServer) { s.URL = "http://x/mcp" }), "not an address"},
		{"stdio with a credential", edit(stdio, func(s *ToolServer) { s.Auth = ToolAuth{Kind: SignInToken, Cred: "x"} }), "secret file"},
		{"stdio for every run", edit(stdio, func(s *ToolServer) { s.AllRuns = true }), "HTTP servers"},
		{"every run, of one project", edit(every, func(s *ToolServer) { s.Scope = Scope{ProjectID: 1, Project: "demo"} }), "All projects"},
		{"a tool name with a space", edit(http, func(s *ToolServer) { s.Tools = []string{"recall learn"} }), "tool name"},
		{"an unknown class", edit(http, func(s *ToolServer) { s.Classes = map[string]string{"recall": "safe"} }), "none of read"},
		{"none with a credential", edit(http, func(s *ToolServer) { s.Auth.Cred = "x" }), "takes no credential"},
		{"a token without its credential", edit(tok, func(s *ToolServer) { s.Auth.Cred = "" }), "needs the credential"},
		{"a token with a user", edit(tok, func(s *ToolServer) { s.Auth.User = "u" }), "User and password"},
		{"basic without the user", edit(basic, func(s *ToolServer) { s.Auth.User = "" }), "both credentials"},
		{"half a template", edit(tpl, func(s *ToolServer) { s.Auth.Field = "" }), "both the vault path"},
		{"a template and a credential", edit(tpl, func(s *ToolServer) { s.Auth.Cred = "x" }), "one credential"},
		{"a template with no mount", edit(tpl, func(s *ToolServer) { s.Auth.Path = "p-{project}" }), "<mount>/<path>"},
		{"a placeholder nobody fills", edit(tpl, func(s *ToolServer) { s.Auth.Path = "m/p-{card}" }), "{card}"},
		{"an unknown sign-in", edit(http, func(s *ToolServer) { s.Auth.Kind = "oauth" }), "none of none"},
	} {
		err := c.s.Validate()
		var r contract.Refusal
		if !errors.As(err, &r) || r.Code != 422 || !strings.Contains(err.Error(), c.say) {
			t.Errorf("%s: got %v, want a 422 saying %q", c.why, err, c.say)
		}
	}
}

// The picker's rule: a server is offered by its own scope; every run's and an agent's own are lines, not ticks.
func TestPickerOf(t *testing.T) {
	demo := Scope{ProjectID: 1, Project: "demo"}
	all := []ToolServer{
		{ID: 1, Name: "memory", Transport: TransportHTTP, AllRuns: true},
		{ID: 2, Name: "deputy_tools", Transport: TransportHTTP, OwnerAgent: "deputy"},
		{ID: 3, Name: "playwright", Transport: TransportStdio},
		{ID: 4, Name: "demo_site", Transport: TransportHTTP, Scope: demo},
	}
	if p := PickerOf(all, "demo"); len(p.Offered) != 2 || !p.Offers(3) || !p.Offers(4) || len(p.Always) != 1 || len(p.Owned) != 1 {
		t.Errorf("demo: %+v", p)
	}
	if p := PickerOf(all, "other"); len(p.Offered) != 1 || !p.Offers(3) || p.Offers(4) {
		t.Errorf("other: %+v", p)
	}
	if p := PickerOf(all, ""); len(p.Offered) != 1 || p.Offers(4) {
		t.Errorf("the template: %+v", p)
	}
}

// Slice 9B: the two sign-ins the broker uses on the host. An OAuth refresh sign-in and the built-in SSH server each name one credential by the field that finds the kind; the SSH server
// and the SSH key belong together.
func TestToolServerBrokerSideSignIns(t *testing.T) {
	oauth := ToolServer{Name: "drive", Transport: TransportHTTP, URL: "https://api.example.com/mcp", Auth: ToolAuth{Kind: SignInOAuthRefresh, Cred: "credentials/drive/refresh_token"}}
	sshs := ToolServer{Name: "hosts", Transport: TransportHTTP, URL: BuiltinSSH, Auth: ToolAuth{Kind: SignInSSHKey, Cred: "credentials/ops-key/private_key"}}
	for _, ok := range []ToolServer{oauth, sshs} {
		if err := ok.Validate(); err != nil {
			t.Errorf("%s: %v", ok.Name, err)
		}
	}
	if !sshs.Builtin() || oauth.Builtin() {
		t.Error("only the server at the built-in address is the broker's own")
	}
	edit := func(s ToolServer, f func(*ToolServer)) ToolServer { f(&s); return s }
	for _, c := range []struct {
		why string
		s   ToolServer
		say string
	}{
		{"oauth with the wrong field", edit(oauth, func(s *ToolServer) { s.Auth.Cred = "credentials/drive/value" }), "refresh_token field"},
		{"oauth without a credential", edit(oauth, func(s *ToolServer) { s.Auth.Cred = "" }), "refresh_token field"},
		{"oauth with a user name", edit(oauth, func(s *ToolServer) { s.Auth.User = "u" }), "no user name"},
		{"ssh with the wrong field", edit(sshs, func(s *ToolServer) { s.Auth.Cred = "credentials/ops-key/value" }), "private_key field"},
		{"the ssh server with no key", edit(sshs, func(s *ToolServer) { s.Auth = ToolAuth{Kind: SignInNone} }), "SSH key"},
		{"an ssh key on a network server", edit(oauth, func(s *ToolServer) { s.Auth = sshs.Auth }), "SSH key"},
		{"the ssh server with a token", edit(sshs, func(s *ToolServer) { s.Auth = ToolAuth{Kind: SignInToken, Cred: "t"} }), "SSH key"},
	} {
		err := c.s.Validate()
		var r contract.Refusal
		if !errors.As(err, &r) || r.Code != 422 || !strings.Contains(err.Error(), c.say) {
			t.Errorf("%s: got %v, want a 422 saying %q", c.why, err, c.say)
		}
	}
	if w := sshs.KindWords(); !strings.Contains(w, "SSH") {
		t.Errorf("kind words %q", w)
	}
	if w := oauth.SignInWords(); !strings.Contains(w, "OAuth refresh token") || strings.Contains(w, "credentials/") {
		t.Errorf("sign-in words %q name the vault path or not the kind", w)
	}
}

// A broker-only field (client secret, refresh token, private key) is never a token or a password: Validate refuses it for the other sign-ins.
func TestABrokerOnlyFieldIsNotATokenOrAPassword(t *testing.T) {
	http := ToolServer{Name: "notes", Transport: TransportHTTP, URL: "https://notes.example/mcp"}
	for _, ref := range []string{"credentials/drive/client_secret", "credentials/drive/refresh_token", "credentials/ops-key/private_key", "projects/demo/ops/private_key"} {
		tok, basic, user := http, http, http
		tok.Auth = ToolAuth{Kind: SignInToken, Cred: ref}
		basic.Auth = ToolAuth{Kind: SignInBasic, Cred: ref, User: "credentials/x/username"}
		user.Auth = ToolAuth{Kind: SignInBasic, Cred: "credentials/x/password", User: ref}
		for _, s := range []ToolServer{tok, basic, user} {
			if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "broker's own") {
				t.Errorf("%s as %s: %v", ref, s.Auth.Kind, err)
			}
		}
	}
}

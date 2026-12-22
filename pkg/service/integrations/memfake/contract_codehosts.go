package memfake

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"agent_orchestrator/pkg/domain/integrations"
)

var forgejoHostConfig = integrations.HostConfig{URLKey: "forgejo_url", RepoKey: "repo", TokenEnv: "FORGEJO_TOKEN"}

func registerHost(t *testing.T, b Backend, h integrations.CodeHost) integrations.CodeHost {
	t.Helper()
	var got integrations.CodeHost
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		var err error
		got, err = r.CodeHosts().Register(ctx, b.Actor, h)
		return err
	}); err != nil {
		t.Fatalf("register %s: %v", h.Name, err)
	}
	return got
}

func getHost(t *testing.T, b Backend, name string) integrations.CodeHost {
	t.Helper()
	h, err := b.UoW.Read().CodeHosts().Get(bg, name)
	if err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	return h
}

func doUnit(t *testing.T, b Backend, what string, fn func(ctx context.Context, r integrations.Repos) error) {
	t.Helper()
	if err := b.UoW.Do(bg, fn); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// A host is registered, read back by name and in the list (by name); a second one with the same name is refused; a missing one is a 404; a write through Read is refused.
func codeHostsRegisterGetList(t *testing.T, b Backend) {
	fj := registerHost(t, b, integrations.CodeHost{Name: "forgejo", Module: "forgejo", WebURL: "http://127.0.0.1:3030", APIURL: "http://127.0.0.1:3030", Bundled: true, HostConfig: forgejoHostConfig})
	registerHost(t, b, integrations.CodeHost{Name: "codeberg", Module: "forgejo", WebURL: "https://codeberg.org", APIURL: "https://codeberg.org", HostConfig: forgejoHostConfig})
	if fj.ID == 0 {
		t.Fatal("Register returned no id")
	}
	got := getHost(t, b, "forgejo")
	if got.ID != fj.ID || got.Module != "forgejo" || got.WebURL != "http://127.0.0.1:3030" || got.APIURL != got.WebURL || !got.Bundled || got.HostConfig != forgejoHostConfig ||
		got.Token != nil || got.WebhookSecret != nil || got.Bot != "" || got.Scopes != nil || !got.LastCheck.At.IsZero() || len(got.Projects) != 0 {
		t.Fatalf("read back %+v", got)
	}
	l, err := b.UoW.Read().CodeHosts().List(bg)
	if err != nil || len(l) != 2 || l[0].Name != "codeberg" || l[1].Name != "forgejo" || l[0].Bundled {
		t.Fatalf("List: %v %+v", err, l)
	}
	err = b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		_, err := r.CodeHosts().Register(ctx, b.Actor, integrations.CodeHost{Name: "forgejo", Module: "forgejo", WebURL: "https://x.test", APIURL: "https://x.test", HostConfig: forgejoHostConfig})
		return err
	})
	refusedWith(t, "a second forgejo", err, 422)
	_, err = b.UoW.Read().CodeHosts().Get(bg, "nope")
	refusedWith(t, "a missing host", err, 404)
	if _, err := b.UoW.Read().CodeHosts().Register(bg, b.Actor, integrations.CodeHost{Name: "ro", Module: "forgejo", WebURL: "https://x.test", APIURL: "https://x.test", HostConfig: forgejoHostConfig}); !errors.Is(err, integrations.ErrReadOnly) {
		t.Fatalf("a write through Read: %v", err)
	}
}

// The token is a credential the host names (tool, connector only, shared), which the credential's uses then name and which cannot be removed under it; a check keeps the bot
// and the scopes (nil: not readable); the webhook secret's managed row is declared once, then named again.
func codeHostsTokenCheckWebhook(t *testing.T, b Backend) {
	h := registerHost(t, b, integrations.CodeHost{Name: "forgejo", Module: "forgejo", WebURL: "http://127.0.0.1:3030", APIURL: "http://127.0.0.1:3030", HostConfig: forgejoHostConfig})
	var tok integrations.Credential
	doUnit(t, b, "token", func(ctx context.Context, r integrations.Repos) error {
		rows, err := r.Credentials().Declare(ctx, b.Actor, []integrations.Credential{integrations.CodeHostToken("agent_orchestrator", "forgejo")})
		if err != nil {
			return err
		}
		tok = rows[0]
		return r.CodeHosts().SetToken(ctx, h.ID, tok.ID)
	})
	got := getHost(t, b, "forgejo")
	if got.Token == nil || got.Token.Name != "codehosts/forgejo/token" || got.Token.Class != integrations.ClassTool || !got.Token.ConnectorOnly || !got.Token.Scope.Global() ||
		got.Token.Vault != (integrations.VaultRef{Mount: "agent_orchestrator", Path: "codehosts/forgejo", Field: "token"}) {
		t.Fatalf("token: %+v", got.Token)
	}
	uses, err := b.UoW.Read().Credentials().UsedBy(bg, []integrations.Credential{tok})
	if err != nil || len(uses[tok.ID]) != 1 || uses[tok.ID][0].Kind != integrations.UseCodeHost || uses[tok.ID][0].Name != "forgejo" {
		t.Fatalf("the token's uses: %v %+v", err, uses)
	}

	at := time.Date(2026, 11, 19, 8, 0, 0, 0, time.UTC)
	doUnit(t, b, "check", func(ctx context.Context, r integrations.Repos) error {
		return r.CodeHosts().RecordCheck(ctx, h.ID, integrations.Check{At: at, OK: true, Text: "answers"}, "paranoia-bot", []string{"read:user"}, h.HostConfig)
	})
	got = getHost(t, b, "forgejo")
	if !got.LastCheck.At.Equal(at) || !got.LastCheck.OK || got.LastCheck.Text != "answers" || got.Bot != "paranoia-bot" || !reflect.DeepEqual(got.Scopes, []string{"read:user"}) {
		t.Fatalf("check: %+v", got)
	}
	doUnit(t, b, "fine-grained check", func(ctx context.Context, r integrations.Repos) error {
		return r.CodeHosts().RecordCheck(ctx, h.ID, integrations.Check{At: at, OK: false, Text: "refused"}, "", nil, h.HostConfig)
	})
	if got = getHost(t, b, "forgejo"); got.Scopes != nil || got.LastCheck.OK || got.Bot != "" {
		t.Fatalf("a check with no scopes: %+v", got)
	}

	var first, second integrations.Credential
	doUnit(t, b, "webhook secret", func(ctx context.Context, r integrations.Repos) error {
		var err error
		first, err = r.CodeHosts().SetWebhookSecret(ctx, h.ID, "agent_orchestrator")
		return err
	})
	doUnit(t, b, "webhook secret again", func(ctx context.Context, r integrations.Repos) error {
		var err error
		second, err = r.CodeHosts().SetWebhookSecret(ctx, h.ID, "agent_orchestrator")
		return err
	})
	if first.ID == 0 || first.ID != second.ID || first.Class != integrations.ClassManaged || first.Name != integrations.WebhookSecretName ||
		first.Vault != (integrations.VaultRef{Mount: "agent_orchestrator", Path: "services/forgejo-webhook", Field: "secret"}) {
		t.Fatalf("webhook secret: %+v %+v", first, second)
	}
	if got = getHost(t, b, "forgejo"); got.WebhookSecret == nil || got.WebhookSecret.ID != first.ID {
		t.Fatalf("the host names its webhook secret: %+v", got.WebhookSecret)
	}
}

// A project with a connector configured by hand reads back as such; assigned to a host it gets the host's module as its connector and the config it was given (the kept keys
// included), and the host lists it; a host with a project is not removed; unassigned, the project keeps its connector and config; then the host goes.
func codeHostsAssignKeepUnassignRemove(t *testing.T, b Backend) {
	p := b.PutProject(t, "alpha")
	hand := map[string]any{"forgejo_url": "http://127.0.0.1:3030", "repo": "owner1/app1", "secrets": map[string]any{"FORGEJO_TOKEN": "projects/alpha/forgejo-token/token"}}
	b.PutConnector(t, "alpha", "forgejo", hand)
	pc, err := b.UoW.Read().CodeHosts().Project(bg, "alpha")
	if err != nil || pc.Project.ProjectID != p.ProjectID || pc.Connector != "forgejo" || pc.Host != "" || pc.Repo != "" || !reflect.DeepEqual(pc.Config, hand) {
		t.Fatalf("by hand: %v %+v", err, pc)
	}
	if a, r, tk := pc.HandRepo(forgejoHostConfig); a != "http://127.0.0.1:3030" || r != "owner1/app1" || tk != "projects/alpha/forgejo-token/token" {
		t.Fatalf("HandRepo: %s %s %s", a, r, tk)
	}
	h := registerHost(t, b, integrations.CodeHost{Name: "forgejo", Module: "forgejo", WebURL: "http://127.0.0.1:3030", APIURL: "http://127.0.0.1:3030", HostConfig: forgejoHostConfig})
	kept := integrations.KeptForRollback(h, "owner1/app1", "main", pc.Config)
	doUnit(t, b, "assign", func(ctx context.Context, r integrations.Repos) error {
		return r.CodeHosts().AssignToProject(ctx, "alpha", h.ID, "owner1/app1", kept)
	})
	pc, err = b.UoW.Read().CodeHosts().Project(bg, "alpha")
	want := map[string]any{"forgejo_url": "http://127.0.0.1:3030", "repo": "owner1/app1", "base": "main", "secrets": map[string]any{"FORGEJO_TOKEN": "projects/alpha/forgejo-token/token"}}
	if err != nil || pc.Host != "forgejo" || pc.Repo != "owner1/app1" || pc.Connector != "forgejo" || !reflect.DeepEqual(pc.Config, want) {
		t.Fatalf("assigned: %v %+v", err, pc)
	}
	if pc.Webhook != nil || pc.WebhookText != "" {
		t.Fatalf("no webhook was tried: %+v", pc)
	}
	doUnit(t, b, "webhook", func(ctx context.Context, r integrations.Repos) error {
		return r.CodeHosts().RecordWebhook(ctx, "alpha", false, "the bot is not an admin")
	})
	if pc, _ = b.UoW.Read().CodeHosts().Project(bg, "alpha"); pc.Webhook == nil || *pc.Webhook || pc.WebhookText != "the bot is not an admin" {
		t.Fatalf("webhook kept: %+v", pc)
	}
	if got := getHost(t, b, "forgejo"); len(got.Projects) != 1 || got.Projects[0].Name != "alpha" || got.Projects[0].Href != "/projects/alpha/settings" {
		t.Fatalf("the host's projects: %+v", got.Projects)
	}
	doUnit(t, b, "unassign", func(ctx context.Context, r integrations.Repos) error { return r.CodeHosts().Unassign(ctx, "alpha") })
	pc, _ = b.UoW.Read().CodeHosts().Project(bg, "alpha")
	if pc.Host != "" || pc.Repo != "" || pc.Connector != "forgejo" || !reflect.DeepEqual(pc.Config, want) || pc.Webhook != nil {
		t.Fatalf("unassigned: %+v", pc)
	}
	doUnit(t, b, "remove", func(ctx context.Context, r integrations.Repos) error { return r.CodeHosts().Remove(ctx, h.ID) })
	if _, err := b.UoW.Read().CodeHosts().Get(bg, "forgejo"); err == nil {
		t.Fatal("the removed host is still there")
	}
	_, err = b.UoW.Read().CodeHosts().Project(bg, "nope")
	refusedWith(t, "a missing project", err, 404)
	err = b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		return r.CodeHosts().AssignToProject(ctx, "alpha", h.ID, "owner1/app1", kept)
	})
	refusedWith(t, "assigning a removed host", err, 404)
}

// The connector of a project follows the project's code host: whichever way the project got on a host, the host's token lists the project's connector and a token of the
// host it left does not (whatever config the row kept for a rollback names). A connector configured by hand lists the credentials its config names, and only while the
// project is not on a host.
func codeHostsConnectorFollowsTheHost(t *testing.T, b Backend) {
	tokenOf := func(name string) (integrations.CodeHost, integrations.Credential) {
		h := registerHost(t, b, integrations.CodeHost{Name: name, Module: "forgejo", WebURL: "http://127.0.0.1:3030", APIURL: "http://127.0.0.1:3030", HostConfig: forgejoHostConfig})
		var tok integrations.Credential
		doUnit(t, b, "token of "+name, func(ctx context.Context, r integrations.Repos) error {
			rows, err := r.Credentials().Declare(ctx, b.Actor, []integrations.Credential{integrations.CodeHostToken("agent_orchestrator", name)})
			if err != nil {
				return err
			}
			tok = rows[0]
			return r.CodeHosts().SetToken(ctx, h.ID, tok.ID)
		})
		return getHost(t, b, name), tok
	}
	connectors := func(tok integrations.Credential) []string {
		uses, err := b.UoW.Read().Credentials().UsedBy(bg, []integrations.Credential{tok})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, u := range uses[tok.ID] {
			if u.Kind == integrations.UseConnector {
				out = append(out, u.Name)
			}
		}
		return out
	}
	pick := func(slug string, h integrations.CodeHost) { // the pick of the project's page, and of Remove's release
		pc, err := b.UoW.Read().CodeHosts().Project(bg, slug)
		if err != nil {
			t.Fatal(err)
		}
		doUnit(t, b, "pick "+h.Name, func(ctx context.Context, r integrations.Repos) error {
			return r.CodeHosts().AssignToProject(ctx, slug, h.ID, "acme/app", integrations.KeptForRollback(h, "acme/app", "main", pc.Config))
		})
	}
	a, tokA := tokenOf("host-a")
	bh, tokB := tokenOf("host-b")
	b.PutProject(t, "p")
	b.PutProject(t, "hand")
	b.PutConnector(t, "hand", "forgejo", map[string]any{"secrets": map[string]any{"FORGEJO_TOKEN": tokA.Name}})
	if got := connectors(tokA); !reflect.DeepEqual(got, []string{"hand"}) {
		t.Fatalf("a connector configured by hand names the token: %v", got)
	}
	pick("p", a)
	if got := connectors(tokA); !reflect.DeepEqual(got, []string{"hand", "p"}) || len(connectors(tokB)) != 0 {
		t.Fatalf("p on host-a: a %v, b %v", got, connectors(tokB))
	}
	pick("p", bh)
	if got := connectors(tokA); !reflect.DeepEqual(got, []string{"hand"}) || !reflect.DeepEqual(connectors(tokB), []string{"p"}) {
		t.Fatalf("p moved to host-b: a %v, b %v", got, connectors(tokB))
	}
	pick("hand", bh) // its config keeps naming host-a's token for a rollback, but the connector is the host's now
	if got := connectors(tokA); len(got) != 0 {
		t.Fatalf("a hand-made config kept for a rollback still holds the token: %v", got)
	}
	if got := connectors(tokB); !reflect.DeepEqual(got, []string{"hand", "p"}) {
		t.Fatalf("both on host-b: %v", got)
	}
}

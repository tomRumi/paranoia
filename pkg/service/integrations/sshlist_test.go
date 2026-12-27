package integrations_test

import (
	"encoding/json"
	"strings"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
)

// The list of allowed commands is in the history before and after, a save from anywhere but the server's page keeps it, and the target page does not turn a listed server into
// another (PAR-222).
func TestAListOfAllowedCommandsIsRecordedAndKept(t *testing.T) {
	s, targets, tools, _ := newTargets(t)
	if _, err := targets.Add(ctx, 1, "demo", previewForm("preview", true)); err != nil {
		t.Fatal(err)
	}
	key := declared(t, &integrations.Credentials{UoW: s, Vault: &fakeVault{vals: map[string][]string{}}, GlobalMount: "agent_orchestrator"},
		domain.NewCredential{Name: "hosts-key", Scope: domain.Scope{Project: "demo"}, Class: domain.ClassBroker, Fields: []string{domain.SSHKeyField, "known_hosts"}})
	hosts, err := tools.Get(ctx, "demo_preview")
	if err != nil {
		t.Fatal(err)
	}
	hosts.URL, hosts.Auth = domain.BuiltinSSH, domain.ToolAuth{Kind: domain.SignInSSHKey, Cred: key.Name}
	hosts.Commands = []string{"uptime"}
	if err := tools.SaveWithCommands(ctx, 1, hosts, false); err != nil {
		t.Fatal(err)
	}
	h, _ := s.Read().History().Recent(ctx, 1)
	var before, after struct{ Commands any }
	if err := json.Unmarshal(h[0].Before, &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(h[0].After, &after); err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(after.Commands); string(got) != `["uptime"]` || before.Commands != nil {
		t.Fatalf("history: before %v after %v", before.Commands, after.Commands)
	}

	wider := hosts
	wider.Commands = []string{"uptime", "rm {text}"}
	if err := tools.Save(ctx, 1, wider, false); integrations.Code(err) != 403 {
		t.Fatalf("a list changed by a plain save: %v", err)
	}
	if err := tools.Save(ctx, 1, hosts, false); err != nil {
		t.Fatalf("the list handed back: %v", err)
	}
	f := domain.TargetSave{Name: "preview", MayChange: true, Server: domain.ToolServer{URL: "https://preview.example.org/mcp", Auth: domain.ToolAuth{Kind: domain.SignInNone}}}
	err = targets.Save(ctx, 1, "demo", "preview", f)
	if integrations.Code(err) != 409 || !strings.Contains(err.Error(), "allowed commands") {
		t.Fatalf("the target page over a listed server: %v", err)
	}
	if got, _ := tools.Get(ctx, "demo_preview"); got.URL != domain.BuiltinSSH || len(got.Commands) != 1 {
		t.Fatalf("the listed server was written: %q %q", got.URL, got.Commands)
	}
}

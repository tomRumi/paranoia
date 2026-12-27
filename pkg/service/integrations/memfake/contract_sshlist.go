package memfake

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// A list of allowed commands is set and cleared only by a save that says so; every other save keeps it, and none turns the server into another kind (PAR-222).
func toolServersCommands(t *testing.T, b Backend) {
	key := declare(t, b, integrations.NewCredential{Name: "hosts-key", Class: integrations.ClassBroker, Fields: []string{integrations.SSHKeyField, "known_hosts"}})[0]
	hosts := integrations.ToolServer{Name: "hosts", Transport: integrations.TransportHTTP, URL: integrations.BuiltinSSH, Auth: integrations.ToolAuth{Kind: integrations.SignInSSHKey, Cred: key.Name}}
	set := person(b, hosts)
	set.SetCommands, set.Server.Commands = true, []string{"uptime", "df -h"}
	mustSave(t, b, set)
	held := func(after string) {
		t.Helper()
		if g := getServer(t, b, "hosts"); g.URL != integrations.BuiltinSSH || !slices.Equal(g.Commands, set.Server.Commands) {
			t.Fatalf("after %s: %q %q", after, g.URL, g.Commands)
		}
	}
	held("the save that sets it")
	mustSave(t, b, person(b, hosts))
	held("a save that says nothing of the list")

	other := hosts
	other.URL, other.Auth = "http://127.0.0.1:8321/mcp", integrations.ToolAuth{Kind: integrations.SignInNone}
	_, _, err := saveServer(t, b, person(b, other)) // `ao mcp add` over the name
	if code(err) != 409 || !strings.Contains(err.Error(), "allowed commands") {
		t.Fatalf("a listed server saved as another kind: %v", err)
	}
	held("the refused save")
	seed := integrations.ToolServerSave{Server: other, By: b.System, KeepScope: true}
	if _, wrote, err := saveServer(t, b, seed); err != nil || wrote {
		t.Fatalf("a seed over a listed server: %v %v", wrote, err)
	}
	held("a seed")

	empty := set
	empty.Server.Commands = []string{"ls | sh"}
	if _, _, err := saveServer(t, b, empty); code(err) != 422 {
		t.Fatalf("a bad line: %v", err)
	}
	clearList := person(b, hosts)
	clearList.SetCommands = true
	mustSave(t, b, clearList)
	if g := getServer(t, b, "hosts"); len(g.Commands) != 0 || g.URL != integrations.BuiltinSSH {
		t.Fatalf("any command: %q %q", g.URL, g.Commands)
	}
}

func code(err error) int {
	var r contract.Refusal
	errors.As(err, &r)
	return r.Code
}

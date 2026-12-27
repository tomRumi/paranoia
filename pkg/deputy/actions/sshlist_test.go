package actions_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy/actions"
	"agent_orchestrator/pkg/domain/integrations"
)

// listedServers is an SSH server held to a list and one that is not, with a key each.
type listedServers struct {
	ts
	saved *[]integrations.ToolServer
}

func sshServerWith(name, cred string, commands ...string) integrations.ToolServer {
	return integrations.ToolServer{Name: name, Transport: "http", URL: integrations.BuiltinSSH, Auth: integrations.ToolAuth{Kind: integrations.SignInSSHKey, Cred: cred}, Commands: commands}
}

func (f listedServers) all() []integrations.ToolServer {
	return []integrations.ToolServer{sshServerWith("hosts", "ro-key", "uptime", "df -h"), sshServerWith("build", "rw-key")}
}

func (f listedServers) Get(_ context.Context, name string) (integrations.ToolServer, error) {
	for _, x := range f.all() {
		if x.Name == name {
			return x, nil
		}
	}
	return integrations.ToolServer{}, contract.Refuse(404, "There is no tool server named %q.", name)
}

func (f listedServers) List(context.Context) ([]integrations.ToolServer, error) { return f.all(), nil }

func (f listedServers) Save(_ context.Context, _ int64, in integrations.ToolServer, _ bool) error {
	*f.saved = append(*f.saved, in)
	return nil
}

// The list of allowed commands is the owner's alone (PAR-222 A5): the deputy-owner saves a listed server only with its list, address and credential as they are.
func TestTheDeputyOwnerCannotWidenAListOfAllowedCommands(t *testing.T) {
	r := &rec{}
	s, _ := services(r)
	var saved []integrations.ToolServer
	s.ToolServers = listedServers{ts: ts{r}, saved: &saved}
	g := &actions.Gateway{Actions: actions.Registry(s), Policy: actions.PolicyOf(s), Logf: func(string, ...any) {},
		On:   func(context.Context, string) (bool, error) { return true, nil },
		Ping: func(context.Context, string, string) error { return nil }}
	do := func(action, in string) error {
		_, err := g.Do(context.Background(), deputy, action, json.RawMessage(in))
		return err
	}
	save := func(x integrations.ToolServer, isNew bool) error {
		in, err := json.Marshal(map[string]any{"server": x, "new": isNew})
		if err != nil {
			t.Fatal(err)
		}
		return do("tool_servers_save", string(in))
	}
	hosts, build := sshServerWith("hosts", "ro-key", "uptime", "df -h"), sshServerWith("build", "rw-key")

	for why, change := range map[string]func(x *integrations.ToolServer){
		"a longer list":      func(x *integrations.ToolServer) { x.Commands = append(x.Commands, "rm {text}") },
		"an emptied list":    func(x *integrations.ToolServer) { x.Commands = []string{} },
		"another credential": func(x *integrations.ToolServer) { x.Auth.Cred = "rw-key" },
		"another address":    func(x *integrations.ToolServer) { x.URL = "http://elsewhere" },
	} {
		x := hosts
		x.Commands = slices.Clone(hosts.Commands)
		change(&x)
		var ref contract.Refusal
		if err := save(x, false); !errors.As(err, &ref) || ref.Code != 403 || !strings.Contains(err.Error(), "owner") {
			t.Errorf("%s: %v", why, err)
		}
	}
	same := build
	same.Auth.Cred = "ro-key"
	twin := sshServerWith("twin", "ro-key")
	for why, err := range map[string]error{
		"another SSH server given the listed credential": save(same, false),
		"a new SSH server with the listed credential":    save(twin, true),
		"a list set on an open server":                   save(sshServerWith("build", "rw-key", "uptime"), false),
		"removing the listed server":                     do("tool_servers_remove", `{"name":"hosts"}`),
	} {
		var ref contract.Refusal
		if !errors.As(err, &ref) || ref.Code != 403 {
			t.Errorf("%s: %v", why, err)
		}
	}
	if len(saved) != 0 || slices.Contains(r.calls, "toolservers.Remove") {
		t.Fatalf("a refused call reached the service: %+v %v", saved, r.calls)
	}

	got, err := g.Do(context.Background(), deputy, "tool_servers_get", json.RawMessage(`{"name":"hosts"}`))
	if err != nil || !strings.Contains(got, "df -h") {
		t.Fatalf("get: %v %s", err, got)
	}
	left := hosts
	left.Commands, left.Note = nil, "a note"
	noted := hosts
	noted.Note = "a note"
	for why, x := range map[string]integrations.ToolServer{"the list handed back": noted, "the list left out": left, "an open server": build} {
		if err := save(x, false); err != nil {
			t.Errorf("%s: %v", why, err)
		}
	}
}

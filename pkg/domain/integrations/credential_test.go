package integrations

import (
	"strings"
	"testing"
)

// CredentialAllowed is lookupRef's rule moved unchanged: the cases of pkg/broker grant_test.go (a connector-only secret, another project's, the run's own, a shared one) and the
// connector's own call.
func TestCredentialAllowed(t *testing.T) {
	ref := func(name, full string, co bool) Credential {
		m, p, err := SplitVaultPath(full)
		if err != nil {
			t.Fatal(err)
		}
		return Credential{Name: name, ConnectorOnly: co, Vault: VaultRef{Mount: m, Path: p}}
	}
	ssh, own, other, shared := ref("demo-ssh", "projects/demo/ssh", true), ref("demo-mcp", "projects/demo/site-mcp", false), ref("other-mcp", "projects/other/site-mcp", false), ref("up-cred", "agent_orchestrator/x/up", false)
	for _, tc := range []struct {
		name    string
		c       Credential
		project string
		conn    bool
		want    string // "" = allowed
	}{
		{"connector-only to a run", ssh, "demo", false, "marked for the connector only"},
		{"connector-only to the connector", ssh, "demo", true, ""},
		{"connector-only of another project to a connector", ssh, "other", true, `belongs to project "demo", and this call is of project "other"`},
		{"another project's", other, "demo", false, `belongs to project "other"`},
		{"the run's own", own, "demo", false, ""},
		{"a shared one", shared, "demo", false, ""},
		{"a shared one, no project", shared, "", false, ""},
		{"a project's, no project", own, "", false, "this run is of no project"},
	} {
		err := CredentialAllowed(tc.c, tc.project, tc.conn)
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestManagedVaultPath(t *testing.T) {
	for p, want := range map[string]bool{
		"agent_orchestrator/memory/ao-p-demo": true, "agent_orchestrator/services/deputy-tools": true, "projects/demo/expected-keys": true, "other_mount/memory/ao-shared": true,
		"projects/demo/memory": false, "projects/demo/services": false, "agent_orchestrator/providers/openrouter": false, "agent_orchestrator/credentials/x": false, "projects/demo/gh": false,
		"projects/expected-keys": false, "nomount": false,
	} {
		if got := ManagedVaultPath(p); got != want {
			t.Errorf("%s: %v, want %v", p, got, want)
		}
	}
}

func TestOfferedTakesOneClassPerUse(t *testing.T) {
	file := Credential{Name: "f", Class: ClassFile, Vault: VaultRef{Mount: "projects", Path: "demo/f"}}
	tool := Credential{Name: "t", Class: ClassTool, Vault: VaultRef{Mount: "agent_orchestrator", Path: "credentials/t"}}
	key := Credential{Name: "k", Class: ClassProviderKey, Vault: VaultRef{Mount: "agent_orchestrator", Path: "providers/k"}}
	for _, tc := range []struct {
		c  Credential
		u  UseKind
		ok bool
	}{
		{file, UseEnvFile, true}, {file, UseToolServer, false}, {file, UseConnector, false},
		{tool, UseToolServer, true}, {tool, UseConnector, true}, {tool, UseSkillSource, true}, {tool, UseCodeHost, true}, {tool, UseEnvFile, false},
		{key, UseProvider, true}, {key, UseEnvFile, false}, {key, UseToolServer, false},
	} {
		if err := Offered(tc.c, For{Use: tc.u, Project: "demo"}); (err == nil) != tc.ok {
			t.Errorf("%s (%s) for %s: %v", tc.c.Name, tc.c.Class, tc.u, err)
		}
	}
}

func TestNewCredentialRows(t *testing.T) {
	g := NewCredential{Name: "site", Class: ClassTool, Fields: []string{"username", "password"}, GlobalMount: "agent_orchestrator"}
	if err := g.Validate(); err != nil {
		t.Fatal(err)
	}
	rows := g.Rows()
	if rows[0].Name != "credentials/site/username" || rows[0].Vault.FullPath() != "agent_orchestrator/credentials/site" || rows[1].Vault.Field != "password" || rows[0].Label != "site" {
		t.Fatalf("shared rows: %+v", rows)
	}
	p := NewCredential{Name: "gh", Scope: Scope{ProjectID: 3, Project: "demo"}, Class: ClassFile, Fields: []string{"value"}}
	if r := p.Rows()[0]; r.Name != "projects/demo/gh/value" || r.Vault.FullPath() != "projects/demo/gh" || ManagedVaultPath(r.Vault.FullPath()) {
		t.Fatalf("project rows: %+v", r)
	}
	long := NewCredential{Name: strings.Repeat("a", 40), Scope: Scope{ProjectID: 3, Project: strings.Repeat("p", 40)}, Class: ClassTool, Fields: []string{strings.Repeat("f", 30)}}
	if long.Validate() == nil {
		t.Fatal("a path over 100 characters was accepted")
	}
}

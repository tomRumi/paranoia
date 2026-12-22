package memfake

import (
	"context"
	"errors"
	"slices"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

const mount = "agent_orchestrator"

func declare(t *testing.T, b Backend, n integrations.NewCredential) []integrations.Credential {
	t.Helper()
	n.GlobalMount = mount
	if err := n.Validate(); err != nil {
		t.Fatal(err)
	}
	var got []integrations.Credential
	err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) (err error) {
		got, err = r.Credentials().Declare(ctx, b.Actor, n.Rows())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func names(cs []integrations.Credential) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

func refusalCode(err error) int {
	var r contract.Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	return 0
}

func credentialsDeclareListRemove(t *testing.T, b Backend) {
	demo := b.PutProject(t, "demo")
	login := declare(t, b, integrations.NewCredential{Name: "site-login", Class: integrations.ClassTool, Fields: []string{"username", "password"}})
	file := declare(t, b, integrations.NewCredential{Name: "gh", Scope: demo, Class: integrations.ClassFile, Fields: []string{"value"}})
	if len(login) != 2 || login[0].ID == 0 || login[0].ID == login[1].ID || login[0].Name != "credentials/site-login/username" || login[0].Vault.FullPath() != mount+"/credentials/site-login" || login[1].Vault.Field != "password" {
		t.Fatalf("declared rows: %+v", login)
	}
	if f := file[0]; f.Name != "projects/demo/gh/value" || f.Class != integrations.ClassFile || f.Scope != demo || f.Label != "gh" {
		t.Fatalf("a project's file credential: %+v", f)
	}
	read := b.UoW.Read().Credentials()
	all, err := read.List(bg, integrations.CredentialFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(all); !slices.Equal(got, []string{"credentials/site-login/password", "credentials/site-login/username", "projects/demo/gh/value"}) {
		t.Fatalf("List: %v", got)
	}
	global := integrations.Scope{}
	if g, _ := read.List(bg, integrations.CredentialFilter{Scope: &global}); len(g) != 2 || g[0].Scope.Global() == false {
		t.Errorf("global scope: %v", names(g))
	}
	if p, _ := read.List(bg, integrations.CredentialFilter{Scope: &demo}); len(p) != 1 || p[0].Scope.ProjectID != demo.ProjectID {
		t.Errorf("project scope: %+v", p)
	}
	if f, _ := read.List(bg, integrations.CredentialFilter{Classes: []integrations.CredentialClass{integrations.ClassFile}}); len(f) != 1 {
		t.Errorf("class file: %v", names(f))
	}
	if g, err := read.Get(bg, "projects/demo/gh/value"); err != nil || g.ID != file[0].ID || g.Scope != demo {
		t.Errorf("Get: %+v %v", g, err)
	}
	if g, err := read.ByID(bg, login[1].ID); err != nil || g.Name != "credentials/site-login/password" || g.Label != "site-login" {
		t.Errorf("ByID: %+v %v", g, err)
	}
	if _, err := read.Get(bg, "nope"); refusalCode(err) != 404 {
		t.Errorf("Get of a missing name: want 404, got %v", err)
	}
	if _, err := read.Declare(bg, b.Actor, login); !errors.Is(err, integrations.ErrReadOnly) {
		t.Errorf("Declare through Read: %v", err)
	}
	err = b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		_, err := r.Credentials().Declare(ctx, b.Actor, login[:1])
		return err
	})
	if refusalCode(err) != 422 {
		t.Errorf("a name that exists: want 422, got %v", err)
	}
	var n int
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) (err error) {
		n, err = r.Credentials().RemoveEntry(ctx, mount+"/credentials/site-login")
		return err
	}); err != nil || n != 2 {
		t.Fatalf("RemoveEntry: %d %v", n, err)
	}
	if left, _ := read.List(bg, integrations.CredentialFilter{}); !slices.Equal(names(left), []string{"projects/demo/gh/value"}) {
		t.Fatalf("after RemoveEntry: %v", names(left))
	}
	// A2.5: a removed row can no more be picked by its id than by its name
	if _, err := read.ByID(bg, login[1].ID); refusalCode(err) != 404 {
		t.Errorf("ByID of a removed row: want 404, got %v", err)
	}
	if _, err := read.Get(bg, "credentials/site-login/password"); refusalCode(err) != 404 {
		t.Errorf("Get of a removed row: want 404, got %v", err)
	}
	if sc, err := b.UoW.Read().Projects().Scope(bg, "demo"); err != nil || sc != demo {
		t.Errorf("Projects.Scope: %+v %v", sc, err)
	}
	if _, err := b.UoW.Read().Projects().Scope(bg, "nope"); refusalCode(err) != 404 {
		t.Errorf("Projects.Scope of a missing project: %v", err)
	}
	if all, err := b.UoW.Read().Projects().Scopes(bg); err != nil || !slices.Contains(all, demo) {
		t.Errorf("Projects.Scopes: %+v %v", all, err)
	}
}

// Rows the product makes itself, declared with the default class, are classed by their path (0725's trigger): hidden unless asked for.
func credentialsManagedByPath(t *testing.T, b Backend) {
	rows := []integrations.Credential{
		{Name: "memory/ao-p-x/admin", Class: integrations.ClassTool, Vault: integrations.VaultRef{Mount: mount, Path: "memory/ao-p-x", Field: "admin"}},
		{Name: "projects/x/expected-keys", Class: integrations.ClassTool, Vault: integrations.VaultRef{Mount: "projects", Path: "x/expected-keys", Field: "keys"}},
		{Name: "deputy-tools-token", Class: integrations.ClassTool, Vault: integrations.VaultRef{Mount: mount, Path: "services/deputy-tools", Field: "token"}},
		{Name: "prov-key", Class: integrations.ClassTool, Vault: integrations.VaultRef{Mount: mount, Path: "providers/openrouter", Field: "api_key"}},
		{Name: "plain", Class: integrations.ClassTool, Vault: integrations.VaultRef{Mount: mount, Path: "credentials/plain", Field: "value"}},
	}
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		_, err := r.Credentials().Declare(ctx, b.Actor, rows)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read := b.UoW.Read().Credentials()
	shown, _ := read.List(bg, integrations.CredentialFilter{})
	if !slices.Equal(names(shown), []string{"plain", "prov-key"}) {
		t.Errorf("without managed: %v", names(shown))
	}
	all, _ := read.List(bg, integrations.CredentialFilter{IncludeManaged: true})
	want := map[string]integrations.CredentialClass{"memory/ao-p-x/admin": integrations.ClassManaged, "projects/x/expected-keys": integrations.ClassManaged, "deputy-tools-token": integrations.ClassManaged,
		"prov-key": integrations.ClassProviderKey, "plain": integrations.ClassTool}
	for _, c := range all {
		if want[c.Name] != c.Class {
			t.Errorf("%s: class %s, want %s", c.Name, c.Class, want[c.Name])
		}
	}
	if len(all) != len(want) {
		t.Errorf("with managed: %v", names(all))
	}
}

// UsedBy finds every kind of use in one call; a provider's or a tool server's use also refuses the delete of the rows.
func credentialsUsedBy(t *testing.T, b Backend) {
	demo := b.PutProject(t, "demo")
	tool := declare(t, b, integrations.NewCredential{Name: "tok", Scope: demo, Class: integrations.ClassTool, Fields: []string{"value"}})[0]
	file := declare(t, b, integrations.NewCredential{Name: "gh", Scope: demo, Class: integrations.ClassFile, Fields: []string{"value"}})[0]
	key := declare(t, b, integrations.NewCredential{Name: "k", Class: integrations.ClassTool, Fields: []string{"value"}})[0]
	idle := declare(t, b, integrations.NewCredential{Name: "idle", Class: integrations.ClassTool, Fields: []string{"value"}})[0]
	b.Use(t, key, integrations.UseProvider, integrations.Scope{})
	b.Use(t, tool, integrations.UseToolServer, integrations.Scope{})
	b.Use(t, tool, integrations.UseConnector, demo)
	b.Use(t, file, integrations.UseEnvFile, demo)
	got, err := b.UoW.Read().Credentials().UsedBy(bg, []integrations.Credential{tool, file, key, idle})
	if err != nil {
		t.Fatal(err)
	}
	kinds := func(id int64) (out []integrations.UseKind) {
		for _, u := range got[id] {
			if u.Href == "" || u.Name == "" {
				t.Errorf("a use with no name or link: %+v", u)
			}
			out = append(out, u.Kind)
		}
		slices.Sort(out)
		return
	}
	if k := kinds(tool.ID); !slices.Equal(k, []integrations.UseKind{integrations.UseConnector, integrations.UseToolServer}) {
		t.Errorf("tool: %v", k)
	}
	if k := kinds(file.ID); !slices.Equal(k, []integrations.UseKind{integrations.UseEnvFile}) || got[file.ID][0].Project != "demo" {
		t.Errorf("file: %v %+v", k, got[file.ID])
	}
	if k := kinds(key.ID); !slices.Equal(k, []integrations.UseKind{integrations.UseProvider}) {
		t.Errorf("provider key: %v", k)
	}
	if len(got[idle.ID]) != 0 {
		t.Errorf("an unused credential has uses: %+v", got[idle.ID])
	}
	err = b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error { // a tombstone: the provider that names it keeps the row; the holders are the service's to release
		_, err := r.Credentials().RemoveEntry(ctx, key.Vault.FullPath())
		return err
	})
	if err != nil {
		t.Errorf("removing a provider's key: %v", err)
	}
}

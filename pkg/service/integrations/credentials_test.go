package integrations_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/service/integrations/memfake"
)

// fakeVault is the broker as the service sees it: it keeps versions per name and what was destroyed, never shows a value.
type fakeVault struct {
	vals      map[string][]string
	destroyed []string
	fail      error
}

func (v *fakeVault) Write(ctx context.Context, name, value string, by int64) error {
	if v.fail != nil {
		return v.fail
	}
	v.vals[name] = append(v.vals[name], value)
	return nil
}

func (v *fakeVault) Destroy(ctx context.Context, name string, by int64) error {
	if v.fail != nil {
		return v.fail
	}
	v.destroyed = append(v.destroyed, name)
	return nil
}

func (v *fakeVault) Meta(ctx context.Context) (map[string]domain.ValueMeta, error) {
	out := map[string]domain.ValueMeta{}
	for n, vs := range v.vals {
		out[n] = domain.ValueMeta{Version: len(vs)}
	}
	return out, nil
}

func newCreds(t *testing.T) (*memfake.Store, *fakeVault, *integrations.Credentials) {
	s := memfake.New(1)
	v := &fakeVault{vals: map[string][]string{}}
	return s, v, &integrations.Credentials{UoW: s, Vault: v, GlobalMount: "agent_orchestrator"}
}

var ctx = context.Background()

func code(err error) int {
	var r contract.Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	return 0
}

func TestDeclareSetRotate(t *testing.T) {
	s, v, c := newCreds(t)
	s.PutProject("demo")
	rows, err := c.Declare(ctx, 1, domain.NewCredential{Name: "site-login", Class: domain.ClassTool, Fields: []string{"username", "password"}}, map[string]string{"username": "u", "password": "p1"})
	if err != nil || len(rows) != 2 {
		t.Fatalf("Declare: %v %+v", err, rows)
	}
	if !slices.Equal(v.vals["credentials/site-login/password"], []string{"p1"}) || !slices.Equal(v.vals["credentials/site-login/username"], []string{"u"}) {
		t.Fatalf("values written: %v", v.vals)
	}
	if err := c.Set(ctx, 1, "credentials/site-login/password", "p2"); err != nil {
		t.Fatal(err)
	}
	l, err := c.List(ctx, domain.CredentialFilter{})
	if err != nil || len(l.Entries) != 1 || l.Entries[0].Value.Version != 2 || len(l.Entries[0].Rows) != 2 || l.Entries[0].Name != "site-login" {
		t.Fatalf("after a rotation: %v %+v", err, l.Entries)
	}
	if _, err := c.Declare(ctx, 1, domain.NewCredential{Name: "gh", Scope: domain.Scope{Project: "demo"}, Class: domain.ClassFile, Fields: []string{"value"}}, nil); err != nil {
		t.Fatal(err)
	}
	h, _ := s.Read().History().Recent(ctx, 10)
	if len(h) != 2 || h[0].Action != "credential.declared" || h[0].ProjectID == nil || h[1].ProjectID != nil {
		t.Fatalf("history: %+v", h)
	}
	for _, e := range h {
		if strings.Contains(e.Summary+string(e.After), "p1") {
			t.Fatalf("a value reached the history: %+v", e)
		}
	}
	for name, n := range map[string]domain.NewCredential{
		"a provider key":             {Name: "k", Class: domain.ClassProviderKey, Fields: []string{"value"}},
		"a managed one":              {Name: "k", Class: domain.ClassManaged, Fields: []string{"value"}},
		"a bad name":                 {Name: "Bad/Name", Class: domain.ClassTool, Fields: []string{"value"}},
		"a file for connectors only": {Name: "k", Class: domain.ClassFile, ConnectorOnly: true, Fields: []string{"value"}},
		"nine fields":                {Name: "k", Class: domain.ClassTool, Fields: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}},
		"a name that exists":         {Name: "site-login", Class: domain.ClassTool, Fields: []string{"username"}},
	} {
		if _, err := c.Declare(ctx, 1, n, nil); code(err) != 422 {
			t.Errorf("%s: want 422, got %v", name, err)
		}
	}
	if _, err := c.Declare(ctx, 1, domain.NewCredential{Name: "x", Scope: domain.Scope{Project: "nope"}, Class: domain.ClassTool, Fields: []string{"value"}}, nil); code(err) != 404 {
		t.Errorf("a project that does not exist: %v", err)
	}
	if err := c.Set(ctx, 1, "credentials/site-login/password", ""); code(err) != 422 {
		t.Errorf("an empty value: %v", err)
	}
	if err := c.Set(ctx, 1, "credentials/site-login/password", strings.Repeat("x", integrations.ValueMax+1)); code(err) != 413 {
		t.Errorf("a value too big: %v", err)
	}
}

// The broker refusing a value keeps the declaration: the owner sets the value on its line.
func TestDeclareKeepsTheRowsWhenAValueIsRefused(t *testing.T) {
	_, v, c := newCreds(t)
	v.fail = contract.Refuse(422, "The value was not saved: the broker refused it (HTTP 400).")
	_, err := c.Declare(ctx, 1, domain.NewCredential{Name: "tok", Class: domain.ClassTool, Fields: []string{"value"}}, map[string]string{"value": "secret-value"})
	if code(err) != 422 || strings.Contains(err.Error(), "secret-value") || !strings.Contains(err.Error(), "was added") {
		t.Fatalf("want a 422 that says the credential was added, got %v", err)
	}
	if l, _ := c.List(ctx, domain.CredentialFilter{}); len(l.Entries) != 1 || l.Entries[0].Value.Version != 0 {
		t.Fatalf("the declaration: %+v", l.Entries)
	}
}

func TestRemoveRefusedWhileAConnectorNamesItThenDestroys(t *testing.T) {
	s, v, c := newCreds(t)
	rows, _ := c.Declare(ctx, 1, domain.NewCredential{Name: "tok", Class: domain.ClassTool, Fields: []string{"user", "pass"}}, map[string]string{"pass": "p"})
	s.PutUse(rows[0].ID, domain.Use{Kind: domain.UseConnector, Name: "demo", Project: "demo", Href: "/projects/demo/settings"})
	err := c.Remove(ctx, 1, rows[1].Name) // the other field: the entry is in use through its first row
	var cr *domain.CannotRemove
	if !errors.As(err, &cr) || len(cr.Open) != 1 || cr.Open[0].Href != "/projects/demo/settings" || integrations.Code(err) != 409 || !strings.Contains(err.Error(), "a connector configured by hand names it") {
		t.Fatalf("want CannotRemove naming the connector, got %v", err)
	}
	if len(v.destroyed) != 0 {
		t.Fatal("the vault entry was destroyed while used")
	}
	s2, v2, c2 := newCreds(t)
	rows, _ = c2.Declare(ctx, 1, domain.NewCredential{Name: "tok", Class: domain.ClassTool, Fields: []string{"user", "pass"}}, nil)
	v2.fail = contract.Refuse(502, "The vault entry was not deleted: the broker did not answer.")
	if err := c2.Remove(ctx, 1, rows[0].Name); code(err) != 502 {
		t.Fatalf("a refused destroy: %v", err)
	}
	if l, _ := c2.List(ctx, domain.CredentialFilter{}); len(l.Entries) != 1 {
		t.Fatal("a refused destroy lost the rows")
	}
	v2.fail = nil
	if err := c2.Remove(ctx, 1, rows[0].Name); err != nil {
		t.Fatal(err)
	}
	if l, _ := c2.List(ctx, domain.CredentialFilter{}); len(l.Entries) != 0 || !slices.Equal(v2.destroyed, []string{rows[0].Name}) {
		t.Fatalf("after Remove: %+v destroyed %v", l.Entries, v2.destroyed)
	}
	h, _ := s2.Read().History().Recent(ctx, 1)
	if h[0].Action != "credential.removed" || !strings.Contains(h[0].Summary, "agent_orchestrator/credentials/tok") {
		t.Fatalf("the history row: %+v", h[0])
	}
	_ = s
}

func TestManagedIsNeverPickedSetOrRemoved(t *testing.T) {
	s, _, c := newCreds(t)
	if err := s.Do(ctx, func(ctx context.Context, r domain.Repos) error {
		_, err := r.Credentials().Declare(ctx, 1, []domain.Credential{{Name: "memory/ao-p-demo/admin", Class: domain.ClassTool, Vault: domain.VaultRef{Mount: "agent_orchestrator", Path: "memory/ao-p-demo", Field: "admin"}}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Set(ctx, 1, "memory/ao-p-demo/admin", "x"); code(err) != 403 {
		t.Errorf("Set of a managed one: %v", err)
	}
	if err := c.Remove(ctx, 1, "memory/ao-p-demo/admin"); code(err) != 403 {
		t.Errorf("Remove of a managed one: %v", err)
	}
	l, _ := c.List(ctx, domain.CredentialFilter{})
	if len(l.Entries) != 0 || l.Managed != 1 {
		t.Errorf("managed hidden and counted: %+v %d", l.Entries, l.Managed)
	}
	for _, u := range []domain.UseKind{domain.UseEnvFile, domain.UseToolServer, domain.UseConnector} {
		if got, _ := c.Choices(ctx, domain.For{Use: u, Project: "demo"}); len(got) != 0 {
			t.Errorf("%s offers a managed one: %+v", u, got)
		}
	}
}

// The pickers: each offers only its own class, the project's own and shared ones, never another project's; connector-only only to a connector. A crafted pick is refused again.
func TestChoicesAndAllowed(t *testing.T) {
	s, _, c := newCreds(t)
	s.PutProject("demo")
	s.PutProject("other")
	decl := func(name, project string, class domain.CredentialClass, co bool) domain.Credential {
		t.Helper()
		rows, err := c.Declare(ctx, 1, domain.NewCredential{Name: name, Scope: domain.Scope{Project: project}, Class: class, ConnectorOnly: co, Fields: []string{"value"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return rows[0]
	}
	demoFile := decl("gh", "demo", domain.ClassFile, false)
	decl("gh", "other", domain.ClassFile, false)
	sharedFile := decl("npmrc", "", domain.ClassFile, false)
	demoTool := decl("site", "demo", domain.ClassTool, false)
	ssh := decl("ssh", "demo", domain.ClassTool, true)
	decl("shared-tool", "", domain.ClassTool, false)
	got := func(f domain.For) []string {
		cs, err := c.Choices(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, x := range cs {
			out = append(out, x.Name)
		}
		return out
	}
	if g := got(domain.For{Use: domain.UseEnvFile, Project: "demo"}); !slices.Equal(g, []string{"credentials/npmrc/value", "projects/demo/gh/value"}) {
		t.Errorf("env file picker of demo: %v", g)
	}
	if g := got(domain.For{Use: domain.UseEnvFile}); !slices.Equal(g, []string{"credentials/npmrc/value"}) {
		t.Errorf("env file picker of the template (no project): %v", g)
	}
	if g := got(domain.For{Use: domain.UseToolServer, Project: "demo"}); !slices.Equal(g, []string{"credentials/shared-tool/value", "projects/demo/site/value"}) {
		t.Errorf("tool server picker of demo: %v", g)
	}
	if g := got(domain.For{Use: domain.UseConnector, Project: "demo"}); !slices.Equal(g, []string{"credentials/shared-tool/value", "projects/demo/site/value", "projects/demo/ssh/value"}) {
		t.Errorf("connector picker of demo: %v", g)
	}
	if err := c.FitsUse(ctx, demoTool.Name, domain.UseToolServer); err != nil {
		t.Errorf("a tool credential fits a tool server: %v", err)
	}
	if err := c.FitsUse(ctx, sharedFile.Name, domain.UseToolServer); code(err) != 422 {
		t.Errorf("a secret file named as a tool server's credential: %v", err)
	}
	if _, err := c.Allowed(ctx, demoFile.ID, domain.For{Use: domain.UseEnvFile, Project: "demo"}); err != nil {
		t.Errorf("demo's own file: %v", err)
	}
	for name, tc := range map[string]struct {
		id   int64
		f    domain.For
		want string
	}{
		"another project's file":      {demoFile.ID, domain.For{Use: domain.UseEnvFile, Project: "other"}, `project "demo"`},
		"a tool credential as a file": {demoTool.ID, domain.For{Use: domain.UseEnvFile, Project: "demo"}, "Duplicate as"},
		"a file as a tool credential": {sharedFile.ID, domain.For{Use: domain.UseToolServer, Project: "demo"}, "tool credential"},
		"connector only to a server":  {ssh.ID, domain.For{Use: domain.UseToolServer, Project: "demo"}, "connector only"},
	} {
		if _, err := c.Allowed(ctx, tc.id, tc.f); code(err) != 422 || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want a 422 naming %q, got %v", name, tc.want, err)
		}
	}
}

// One value, two uses: two credentials, two names. Duplicate makes the second with the same fields and scope and its own value; the first keeps its class.
func TestDuplicateAs(t *testing.T) {
	s, v, c := newCreds(t)
	s.PutProject("demo")
	src, _ := c.Declare(ctx, 1, domain.NewCredential{Name: "github", Scope: domain.Scope{Project: "demo"}, Class: domain.ClassTool, Fields: []string{"token"}}, map[string]string{"token": "t"})
	rows, err := c.Duplicate(ctx, 1, src[0].Name, "github-file", domain.ClassFile, map[string]string{"token": "t"})
	if err != nil || len(rows) != 1 || rows[0].Class != domain.ClassFile || rows[0].Scope.Project != "demo" || rows[0].Vault.Field != "token" || rows[0].Name == src[0].Name {
		t.Fatalf("Duplicate: %v %+v", err, rows)
	}
	if len(v.vals[rows[0].Name]) != 1 {
		t.Fatal("the duplicate's value was not written")
	}
	if first, _ := s.Read().Credentials().Get(ctx, src[0].Name); first.Class != domain.ClassTool {
		t.Fatalf("the first changed class: %+v", first)
	}
	h, _ := s.Read().History().Recent(ctx, 1)
	if !strings.Contains(h[0].Summary, "a duplicate of github") {
		t.Fatalf("history: %+v", h[0])
	}
}

func TestNoBrokerRefusesWritesButLists(t *testing.T) {
	s := memfake.New(1)
	c := &integrations.Credentials{UoW: s, GlobalMount: "agent_orchestrator"}
	if _, err := c.Declare(ctx, 1, domain.NewCredential{Name: "x", Class: domain.ClassTool, Fields: []string{"value"}}, nil); code(err) != 503 {
		t.Errorf("Declare without a broker: %v", err)
	}
	if l, err := c.List(ctx, domain.CredentialFilter{}); err != nil || l.VaultWords == "" {
		t.Errorf("List without a broker: %v %+v", err, l)
	}
}

package broker

import (
	"context"
	"strings"
	"testing"

	"agent_orchestrator/pkg/ready"
)

// Finding 4: which secrets a run may be given is decided in one place (RunSecretRef), for the provider key and for every MCP credential. A secret marked for the connector only,
// and a secret of another project, never reach a grant: the run is not started, with words.
func TestAGrantNeverNamesAConnectorOnlySecretOrAnotherProjectsSecret(t *testing.T) {
	w := newWorld(t, opts{})
	ctx := context.Background()
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := w.pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`INSERT INTO ao.secret_refs(name, bao_path, bao_field, connector_only) VALUES ('demo-ssh','projects/demo/ssh','private_key', true), ('demo-mcp','projects/demo/site-mcp','password', false), ('other-mcp','projects/other/site-mcp','password', false)`)
	use := func(name string) { // the env's MCP server and the provider both name the same secret in turn
		x(`UPDATE ao.mcp_servers SET rw_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name=$1)`, name)
	}
	refused := func(what, name, want string) {
		t.Helper()
		_, err := BuildGrant(ctx, w.pool, w.key)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s (%s): err = %v, want a refusal naming %q", what, name, err, want)
		}
	}
	use("demo-ssh")
	refused("a connector-only secret as an MCP credential", "demo-ssh", "connector only")
	x(`UPDATE ao.providers SET secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='demo-ssh') WHERE name='fakeprov'`)
	use("up-cred")
	refused("a connector-only secret as the provider key", "demo-ssh", "connector only")
	x(`UPDATE ao.providers SET secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='prov-key') WHERE name='fakeprov'`)
	use("other-mcp")
	refused("another project's credential", "other-mcp", `project "other"`)
	use("demo-mcp")
	g, err := BuildGrant(ctx, w.pool, w.key)
	if err != nil || g.Servers[0].Cred == nil || g.Servers[0].Cred.Name != "demo-mcp" {
		t.Fatalf("the run's own project's credential is refused (control): %v %+v", err, g.Servers)
	}
	use("up-cred") // paths outside the projects mount carry no project: the shared ones stay usable
	if _, err := BuildGrant(ctx, w.pool, w.key); err != nil {
		t.Fatalf("a shared secret is refused (control): %v", err)
	}
}

// One rule decides which credential a run is given (ready.CredentialFor): the grant and the readiness check must always look at the same secret. Here every mode and every
// strategy, with and without a read-only credential: the path readiness asks the vault about is the path the grant names.
func TestReadinessChecksTheSecretTheGrantNames(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"ro", "rw"} {
		for _, strategy := range []string{"source_credential", "gateway_allowlist", "no_writes"} {
			for _, withRo := range []bool{true, false} {
				w := newWorld(t, opts{mode: mode})
				w.pool.Exec(ctx, `INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('ro-cred','agent_orchestrator/ci/ro','value')`)
				w.pool.Exec(ctx, `UPDATE ao.mcp_servers SET ro_strategy=$1, ro_secret_ref_id=CASE WHEN $2 THEN (SELECT id FROM ao.secret_refs WHERE name='ro-cred') END`, strategy, withRo)
				g, err := BuildGrant(ctx, w.pool, w.key)
				if err != nil || len(g.Servers) != 1 || g.Servers[0].Cred == nil {
					t.Fatalf("%s %s ro=%v: grant %v %+v", mode, strategy, withRo, err, g.Servers)
				}
				want := g.Servers[0].Cred.Mount + "/" + g.Servers[0].Cred.Path
				var asked []string
				h := &ready.Host{DB: w.pool, P: ready.Probes{SecretExists: func(_ context.Context, p string) (bool, error) { asked = append(asked, p); return true, nil }}}
				if _, err := h.Check(ctx, w.key); err != nil {
					t.Fatal(err)
				}
				found := false
				for _, p := range asked {
					found = found || p == want
				}
				if !found {
					t.Errorf("%s run, %s, read-only credential set=%v: the grant uses %s, readiness asked about %v", mode, strategy, withRo, want, asked)
				}
			}
		}
	}
}

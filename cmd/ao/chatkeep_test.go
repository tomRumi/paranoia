package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	pkgchat "agent_orchestrator/pkg/chat"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

type keptVault map[string]string

func (v keptVault) Write(_ context.Context, name, value string, _ int64) error {
	v[name] = value
	return nil
}
func (v keptVault) Destroy(_ context.Context, name string, _ int64) error {
	delete(v, name)
	return nil
}
func (v keptVault) Meta(context.Context) (map[string]domain.ValueMeta, error) { return nil, nil }

// A login kept "for the project's agents" from a chat request (PAR-110 A4) signs in the server for that project and for no other: a server only this project uses is signed
// in itself; a shared one stays as it is and the project gets its own copy.
func TestALoginKeptFromASessionIsOneProjectsOnly(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(map[bool]string{false: "own server", true: "shared server"}[shared], func(t *testing.T) {
			ctx := context.Background()
			pool, err := store.Open(ctx, dbtest.New(t))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
				t.Fatal(err)
			}
			exec := func(q string, args ...any) {
				if _, err := pool.Exec(ctx, q, args...); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			var by, server int64
			if err := pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&by); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRow(ctx, `INSERT INTO ao.mcp_servers(name, transport, url, ro_strategy) VALUES ('shop','http','https://shop.example.com/mcp','gateway_allowlist') RETURNING id`).Scan(&server); err != nil {
				t.Fatal(err)
			}
			using := []string{"demo"}
			if shared {
				using = append(using, "second")
			}
			for _, p := range using {
				exec(`UPDATE ao.env_versions SET mcp_server_ids=ARRAY[$1::bigint] WHERE id IN (SELECT e.current_version_id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.slug=$2)`, server, p)
			}
			vault := keptVault{}
			uow := store.UnitOfWork{DB: pool}
			k := chatKeeper{DB: pool, Creds: &integrations.Credentials{UoW: uow, Vault: vault, GlobalMount: "agent_orchestrator"}, Tools: &integrations.ToolServers{UoW: uow, Never: neverList{pool}}}
			const token = "kept-token-0123456789abcdef"
			got, err := k.Keep(ctx, by, server, "demo", pkgchat.Login{Kind: domain.SignInToken, Token: token, Keep: true})
			if err != nil {
				t.Fatal(err)
			}
			if (got != server) != shared {
				t.Fatalf("server %d kept as %d", server, got)
			}
			var scheme, path string
			if err := pool.QueryRow(ctx, `SELECT m.auth_scheme, c.bao_path FROM ao.mcp_servers m JOIN ao.secret_refs c ON c.id=m.rw_secret_ref_id AND c.session_chat IS NULL WHERE m.id=$1`, got).Scan(&scheme, &path); err != nil {
				t.Fatal(err)
			}
			if scheme != "bearer" || !strings.Contains(path, "projects/demo/") || len(vault) != 1 {
				t.Fatalf("signed in with %q from %q, %d values", scheme, path, len(vault))
			}
			var others int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id JOIN ao.env_versions v ON v.id=e.current_version_id
				JOIN ao.mcp_servers m ON m.id=ANY(v.mcp_server_ids) WHERE p.slug<>'demo' AND m.rw_secret_ref_id IS NOT NULL AND m.name LIKE 'shop%'`).Scan(&others); err != nil || others != 0 {
				t.Fatalf("%d other projects reach the login: %v", others, err)
			}
		})
	}
}

// A shared SSH server held to a list is copied for the project with its list: the project's key runs no more than the shared server does (PAR-222).
func TestTheProjectsCopyOfAListedSSHServerKeepsTheList(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var by int64
	if err := pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&by); err != nil {
		t.Fatal(err)
	}
	uow, vault := store.UnitOfWork{DB: pool}, keptVault{}
	k := chatKeeper{DB: pool, Creds: &integrations.Credentials{UoW: uow, Vault: vault, GlobalMount: "agent_orchestrator"}, Tools: &integrations.ToolServers{UoW: uow, Never: neverList{pool}}}
	rows, err := k.Creds.Declare(ctx, by, domain.NewCredential{Name: "hosts-key", Class: domain.ClassBroker, Fields: []string{domain.SSHKeyField, "known_hosts"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Tools.SaveWithCommands(ctx, by, domain.ToolServer{Name: "hosts", Transport: domain.TransportHTTP, URL: domain.BuiltinSSH,
		Auth: domain.ToolAuth{Kind: domain.SignInSSHKey, Cred: rows[0].Name}, Commands: []string{"uptime"}}, true); err != nil {
		t.Fatal(err)
	}
	var server int64
	if err := pool.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name='hosts'`).Scan(&server); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"demo", "second"} {
		if _, err := pool.Exec(ctx, `UPDATE ao.env_versions SET mcp_server_ids=ARRAY[$1::bigint] WHERE id IN (SELECT e.current_version_id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.slug=$2)`, server, p); err != nil {
			t.Fatal(err)
		}
	}
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := k.Keep(ctx, by, server, "demo", pkgchat.Login{Kind: domain.SignInSSHKey, Key: string(pem.EncodeToMemory(block)), KnownHosts: "host.example ssh-ed25519 AAAA", Keep: true})
	if err != nil {
		t.Fatal(err)
	}
	var commands []string
	var url string
	if err := pool.QueryRow(ctx, `SELECT url, ssh_commands FROM ao.mcp_servers WHERE id=$1`, got).Scan(&url, &commands); err != nil {
		t.Fatal(err)
	}
	if got == server || url != domain.BuiltinSSHListed || !slices.Equal(commands, []string{"uptime"}) {
		t.Fatalf("server %d kept as %d: %q %q", server, got, url, commands)
	}
}

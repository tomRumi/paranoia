package store_test

import (
	"context"
	"testing"
	"time"

	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// A Remove leaves a tombstone (migration 0739): the row stays with removed_at set, so an agent version, a run or an environment version that used it still shows its name; it is in
// no list and no Get, the name can be used again by a new row, and a second removed row of the same name is no conflict.
func TestARemovedObjectKeepsItsRowAndLeavesEveryList(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	uow := store.UnitOfWork{DB: pool}
	var by int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','t') RETURNING id`).Scan(&by); err != nil {
		t.Fatal(err)
	}
	live := func(table, name string) (n int) {
		pool.QueryRow(ctx, `SELECT count(*) FROM ao.`+table+` WHERE name=$1 AND removed_at IS NULL`, name).Scan(&n)
		return
	}
	kept := func(table, name string) (n int) {
		pool.QueryRow(ctx, `SELECT count(*) FROM ao.`+table+` WHERE name=$1 AND removed_at IS NOT NULL`, name).Scan(&n)
		return
	}
	// a provider with a model an agent version is on
	mk := func() integrations.Provider {
		var p integrations.Provider
		if err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
			var err error
			p, err = r.Providers().Create(ctx, integrations.Provider{Name: "openrouter", Wire: "openai", BaseURL: "https://x.test/v1", Auth: integrations.AuthNone, Enabled: true})
			if err == nil {
				err = r.Providers().PutModel(ctx, p.ID, integrations.Model{ID: "m1", Enabled: true})
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := mk()
	dbtest.AgentVersion(t, ctx, pool, "engineer", "openrouter", "m1", by)
	if err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error { return r.Providers().Remove(ctx, p.ID) }); err != nil {
		t.Fatalf("a provider an agent version names is removed as a tombstone: %v", err)
	}
	if _, err := uow.Read().Providers().Get(ctx, "openrouter"); err == nil {
		t.Fatal("a removed provider is still found")
	}
	if l, _ := uow.Read().Providers().List(ctx); len(l) != 0 {
		t.Fatalf("a removed provider is in the list: %+v", l)
	}
	var name string
	if err := pool.QueryRow(ctx, `SELECT p.name FROM ao.agent_versions av JOIN ao.providers p ON p.id=av.provider_id`).Scan(&name); err != nil || name != "openrouter" {
		t.Fatalf("the agent version no longer shows its provider: %q %v", name, err)
	}
	if kept("providers", "openrouter") != 1 {
		t.Fatal("the row is not kept")
	}
	var modelsLive int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.provider_models WHERE provider_id=$1 AND removed_at IS NULL`, p.ID).Scan(&modelsLive)
	if modelsLive != 0 {
		t.Fatalf("a removed provider's model is live: %d", modelsLive)
	}
	again := mk() // the name is free again
	if again.ID == p.ID || live("providers", "openrouter") != 1 {
		t.Fatalf("the name was not free: %d %d", again.ID, live("providers", "openrouter"))
	}
	if err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error { return r.Providers().Remove(ctx, again.ID) }); err != nil || kept("providers", "openrouter") != 2 {
		t.Fatalf("two removed rows of one name: %v %d", err, kept("providers", "openrouter"))
	}

	// a model: removed, listed no more, brought back by adding it again
	p = mk()
	rm := func(model string) error {
		return uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
			return r.Providers().RemoveModel(ctx, p.ID, model)
		})
	}
	if err := rm("m1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := uow.Read().Providers().Get(ctx, "openrouter"); len(got.Models) != 0 {
		t.Fatalf("a removed model is listed: %+v", got.Models)
	}
	if err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		return r.Providers().PutModel(ctx, p.ID, integrations.Model{ID: "m1", Enabled: true})
	}); err != nil {
		t.Fatal(err)
	}
	if got, _ := uow.Read().Providers().Get(ctx, "openrouter"); len(got.Models) != 1 {
		t.Fatalf("a model added again: %+v", got.Models)
	}

	// a tool server (the seed's too), a skill source, a code host and a credential
	for _, c := range []struct{ table, name string }{{"mcp_servers", "site"}, {"skill_sources", "team"}, {"code_hosts", "gitea-test"}, {"secret_refs", "tok"}} {
		ins := map[string]string{
			"mcp_servers":   `INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy) VALUES ($1,'http','http://127.0.0.1:9/mcp','gateway_allowlist') RETURNING id`,
			"skill_sources": `INSERT INTO ao.skill_sources(name,kind,url,ref) VALUES ($1,'git','https://x.test/t.git','main') RETURNING id`,
			"code_hosts":    `INSERT INTO ao.code_hosts(name,module,web_url,api_url,host_config) VALUES ($1,'forgejo','http://x.test','http://x.test','{"url_key":"u","repo_key":"r","token_env":"t"}') RETURNING id`,
			"secret_refs":   `INSERT INTO ao.secret_refs(name,bao_path,bao_field) VALUES ($1,'agent_orchestrator/credentials/tok','value') RETURNING id`,
		}[c.table]
		var id int64
		if err := pool.QueryRow(ctx, ins, c.name).Scan(&id); err != nil {
			t.Fatalf("%s: %v", c.table, err)
		}
		err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
			switch c.table {
			case "mcp_servers":
				return r.ToolServers().Drop(ctx, id)
			case "skill_sources":
				return r.SkillSources().Remove(ctx, id)
			case "code_hosts":
				return r.CodeHosts().Remove(ctx, id)
			}
			_, err := r.Credentials().RemoveEntry(ctx, "agent_orchestrator/credentials/tok")
			return err
		})
		if err != nil || live(c.table, c.name) != 0 || kept(c.table, c.name) != 1 {
			t.Fatalf("%s: removed %v live %d kept %d", c.table, err, live(c.table, c.name), kept(c.table, c.name))
		}
		if _, err := pool.Exec(ctx, ins, c.name); err != nil { // the name is free again
			t.Fatalf("%s: a removed name used again: %v", c.table, err)
		}
		if live(c.table, c.name) != 1 {
			t.Fatalf("%s: the new row is not live", c.table)
		}
	}
	if l, _ := uow.Read().ToolServers().List(ctx); len(l) != 1 || l[0].Name != "site" {
		t.Fatalf("the tool servers listed: %+v", l)
	}
	if l, _ := uow.Read().SkillSources().List(ctx); len(l) != 2 { // local and the new team
		t.Fatalf("the skill sources listed: %+v", l)
	}
	if l, _ := uow.Read().CodeHosts().List(ctx); len(l) != 1 {
		t.Fatalf("the code hosts listed: %+v", l)
	}
	if _, err := uow.Read().Credentials().Get(ctx, "tok"); err != nil {
		t.Fatalf("the new credential of a removed name: %v", err)
	}
}

// The holders of a provider are the agents whose current version is on it (an older version is history), and a run that is going on it is named.
func TestAProviderIsHeldByTheCurrentVersionsOnly(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	uow := store.UnitOfWork{DB: pool}
	var by int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','t') RETURNING id`).Scan(&by); err != nil {
		t.Fatal(err)
	}
	var old, now integrations.Provider
	if err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		var err error
		if old, err = r.Providers().Create(ctx, integrations.Provider{Name: "old", Wire: "openai", BaseURL: "https://x.test/v1", Auth: integrations.AuthNone, Enabled: true}); err != nil {
			return err
		}
		if now, err = r.Providers().Create(ctx, integrations.Provider{Name: "now", Wire: "openai", BaseURL: "https://x.test/v1", Auth: integrations.AuthNone, Enabled: true}); err != nil {
			return err
		}
		if err = r.Providers().PutModel(ctx, old.ID, integrations.Model{ID: "a", Enabled: true}); err != nil {
			return err
		}
		return r.Providers().PutModel(ctx, now.ID, integrations.Model{ID: "b", Enabled: true})
	}); err != nil {
		t.Fatal(err)
	}
	dbtest.AgentVersion(t, ctx, pool, "engineer", "old", "a", by)
	dbtest.AgentVersion(t, ctx, pool, "engineer", "now", "b", by)
	if _, err := pool.Exec(ctx, `UPDATE ao.agents SET current_version_id=(SELECT max(id) FROM ao.agent_versions) WHERE name='engineer'`); err != nil {
		t.Fatal(err)
	}
	r := uow.Read().Providers()
	if u, _ := r.UsedBy(ctx, old.ID, ""); len(u) != 0 {
		t.Fatalf("an older version holds nothing: %+v", u)
	}
	if u, _ := r.UsedBy(ctx, now.ID, "b"); len(u) != 1 || u[0].Name != "engineer" || u[0].Href != "/agents/engineer/config" {
		t.Fatalf("the current version holds it: %+v", u)
	}
	if u, _ := r.UsedBy(ctx, now.ID, "other"); len(u) != 0 {
		t.Fatalf("another model: %+v", u)
	}
	if l, _ := r.LiveRuns(ctx, now.ID, ""); len(l) != 0 {
		t.Fatalf("no run is going: %+v", l)
	}
	// a model only the subagent uses holds it too; an archived agent holds it as an archived agent (nothing writes it, an unarchive must not land on a removed model)
	if err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		return r.Providers().PutModel(ctx, old.ID, integrations.Model{ID: "a2", Enabled: true})
	}); err != nil {
		t.Fatal(err)
	}
	dbtest.AgentVersion(t, ctx, pool, "helper", "old", "a", by)
	if _, err := pool.Exec(ctx, `UPDATE ao.agent_versions SET subagent_model='a2' WHERE id=(SELECT current_version_id FROM ao.agents WHERE name='helper')`); err != nil {
		t.Fatal(err)
	}
	if u, _ := r.UsedBy(ctx, old.ID, "a2"); len(u) != 1 || u[0].Name != "helper" || u[0].Kind != integrations.UseAgent {
		t.Fatalf("a subagent model holds it: %+v", u)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.agents SET archived_at=now() WHERE name='helper'`); err != nil {
		t.Fatal(err)
	}
	if u, _ := r.UsedBy(ctx, old.ID, ""); len(u) != 1 || u[0].Kind != integrations.UseArchivedAgent {
		t.Fatalf("an archived agent holds it: %+v", u)
	}
}

// A name used again by a new row: the reads by name are of the live row, never of the tombstone that has the same name (a check recorded, a credential found for a run).
func TestReadsByNameAreOfTheLiveRowAfterANameIsUsedAgain(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	uow := store.UnitOfWork{DB: pool}
	mk := func() int64 {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy) VALUES ('site','http','http://127.0.0.1:9/mcp','gateway_allowlist') RETURNING id`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := mk()
	if err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error { return r.ToolServers().Drop(ctx, old) }); err != nil {
		t.Fatal(err)
	}
	now := mk()
	if err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		return r.ToolServers().RecordCheck(ctx, "site", integrations.Check{At: time.Now(), OK: true, Text: "fine"})
	}); err != nil {
		t.Fatal(err)
	}
	var onOld, onNow string
	pool.QueryRow(ctx, `SELECT last_check_text FROM ao.mcp_servers WHERE id=$1`, old).Scan(&onOld)
	pool.QueryRow(ctx, `SELECT last_check_text FROM ao.mcp_servers WHERE id=$1`, now).Scan(&onNow)
	if onOld != "" || onNow != "fine" {
		t.Fatalf("the check was recorded on the tombstone %q / the live row %q", onOld, onNow)
	}
	if got, err := uow.Read().ToolServers().Get(ctx, "site"); err != nil || got.ID != now {
		t.Fatalf("Get by name: %+v %v", got, err)
	}
}

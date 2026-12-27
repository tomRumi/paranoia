package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	pkgchat "agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/domain/environment"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/store"
)

// chatKeeper saves a login typed into a chat request "for the project's agents" (PAR-110), through the same services the Credentials and Tool servers pages use.
type chatKeeper struct {
	DB    *pgxpool.Pool
	Creds *integrations.Credentials
	Tools *integrations.ToolServers
}

// Keep declares a credential of the project and signs the server in with it. A server other projects (or the template) use too is left as it is: the project gets a server of its own.
func (k chatKeeper) Keep(ctx context.Context, by, serverID int64, project string, l pkgchat.Login) (int64, error) {
	var name string
	if err := k.DB.QueryRow(ctx, `SELECT name FROM ao.mcp_servers WHERE id=$1 AND removed_at IS NULL`, serverID).Scan(&name); err != nil {
		return 0, fmt.Errorf("the server cannot be read: %w", err)
	}
	ts, err := k.Tools.Get(ctx, name)
	if err != nil {
		return 0, err
	}
	shared := slices.ContainsFunc(ts.UsedBy, func(u domain.Use) bool { return u.ProjectRuns() && u.Project != project })
	fields, values, err := l.Fields()
	if err != nil {
		return 0, err
	}
	cred, err := k.freeCredential(ctx, project, name)
	if err != nil {
		return 0, err
	}
	class := domain.ClassTool
	if l.Kind == domain.SignInSSHKey {
		class = domain.ClassBroker
	}
	rows, err := k.Creds.Declare(ctx, by, domain.NewCredential{Name: cred, Scope: domain.Scope{Project: project}, Class: class, Fields: fields}, values)
	if err != nil {
		return 0, err
	}
	byField := map[string]string{}
	for _, r := range rows {
		byField[r.Vault.Field] = r.Name
	}
	ts.Auth = domain.ToolAuth{Kind: l.Kind, Cred: byField[fields[0]]}
	if l.Kind == domain.SignInBasic {
		ts.Auth.Cred, ts.Auth.User = byField["password"], byField["user"]
	}
	ts.Scope = domain.Scope{Project: project}
	ts.Classes = nil // a save classes as the owner's own word; what the owner never classed must not become so
	if !shared {
		if err := k.Tools.Save(ctx, by, ts, false); err != nil {
			return 0, err
		}
		return serverID, nil
	}
	ts.UsedBy, ts.ID, ts.OwnerAgent, ts.AllRuns = nil, 0, "", false
	ts.Name, err = k.freeServer(ctx, name, project)
	if err != nil {
		return 0, err
	}
	if err := k.Tools.SaveWithCommands(ctx, by, ts, true); err != nil { // the project's own copy runs only what the shared server runs
		return 0, err
	}
	var id int64
	err = pgx.BeginFunc(ctx, k.DB, func(tx pgx.Tx) error { return k.point(ctx, tx, by, project, serverID, ts.Name, &id) })
	return id, err
}

// point moves what gave the project the shared server (its environment's list and slots, its targets) to the project's own copy, and copies the tools' classes as they are.
func (k chatKeeper) point(ctx context.Context, tx pgx.Tx, by int64, project string, old int64, copyName string, id *int64) error {
	var pid, env int64
	var mcp []int64
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT p.id, e.id, coalesce(ev.mcp_server_ids,'{}'), ev.slots FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id JOIN ao.env_versions ev ON ev.id=e.current_version_id
		WHERE p.slug=$1`, project).Scan(&pid, &env, &mcp, &raw); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name=$1 AND removed_at IS NULL`, copyName).Scan(id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.mcp_servers n SET ro_strategy=o.ro_strategy, require_tools=o.require_tools FROM ao.mcp_servers o WHERE n.id=$1 AND o.id=$2`, *id, old); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.mcp_tools(server_id, name, class, owner_class, description) SELECT $1, name, class, owner_class, description FROM ao.mcp_tools WHERE server_id=$2
		ON CONFLICT (server_id, name) DO UPDATE SET class=EXCLUDED.class, owner_class=EXCLUDED.owner_class`, *id, old); err != nil {
		return err
	}
	slots, err := environment.ParseSlots(raw)
	if err != nil {
		return err
	}
	change := map[string]environment.SlotAnswer{}
	for slot, a := range slots {
		if a.Server == old {
			change[slot] = environment.SlotAnswer{Server: *id}
		}
	}
	listed := slices.Contains(mcp, old)
	if listed || len(change) > 0 {
		for i := range mcp {
			if mcp[i] == old {
				mcp[i] = *id
			}
		}
		ch := store.EnvChange{Note: "a login kept from a chat session: the project's own copy of a shared tool server"}
		if listed {
			ch.MCP = mcp
		}
		if len(change) > 0 {
			ch.Slots = change
		}
		if _, err := store.NewEnvVersion(ctx, tx, env, by, ch); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE ao.project_targets SET tool_server_id=$3 WHERE project_id=$1 AND tool_server_id=$2 AND removed_at IS NULL`, pid, old, *id)
	return err
}

// freeCredential is a credential name the project does not use yet.
func (k chatKeeper) freeCredential(ctx context.Context, project, server string) (string, error) {
	base := strings.Trim(strings.ReplaceAll(server, "_", "-"), "-")
	for strings.Contains(base, "--") {
		base = strings.ReplaceAll(base, "--", "-")
	}
	base = strings.TrimRight(base[:min(len(base), 30)], "-")
	for i := 1; i < 100; i++ {
		name := base + "-login"
		if i > 1 {
			name = fmt.Sprintf("%s-%d", name, i)
		}
		var used bool
		if err := k.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.secret_refs WHERE starts_with(name, $1))`, "projects/"+project+"/"+name+"/").Scan(&used); err != nil || !used {
			return name, err
		}
	}
	return "", fmt.Errorf("no free credential name for %s", server)
}

func (k chatKeeper) freeServer(ctx context.Context, server, project string) (string, error) {
	base := server + "_" + strings.ReplaceAll(project, "-", "_")
	base = base[:min(len(base), 37)]
	for i := 1; i < 100; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s_%d", base, i)
		}
		var used bool
		if err := k.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.mcp_servers WHERE name=$1 AND removed_at IS NULL)`, name).Scan(&used); err != nil || !used {
			return name, err
		}
	}
	return "", fmt.Errorf("no free server name for %s", server)
}

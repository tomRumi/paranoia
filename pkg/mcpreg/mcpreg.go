// Package mcpreg is how `ao mcp add` and the memory seed register an HTTP MCP server: a thin wrapper of the store's tool servers (pkg/store toolservers.go, the one write of
// ao.mcp_servers), whose rule is the domain's (pkg/domain/integrations ToolServer). It says what those callers carry and the page does not: a class for the listed tools, the
// read-only strategy, the tools the ready check requires; the scope is never said here (a row keeps its own, a new one takes its credential's project, migration 0727). The
// Resources → Tool servers page writes through pkg/service/integrations instead. The target servers of a project's seed/projects/*/mcp.json are added by pkg/seed (stdio
// commands, basic auth, a readiness probe), never replaced. The back end is any MCP server: nothing in this package knows what it is for.
package mcpreg

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/store"
)

// Querier is the part of a pgx pool or transaction this package needs.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Server is what a registration says. The credential is at most one of: Secret (the name of a secrets row, one value for every run) or CredPath with CredField (a template: "{project}" is
// the run's project slug and "{agent}" its agent, so each agent holds its own token); neither means no credential.
type Server struct {
	Name, URL           string
	Tools               []string // the tools a run is shown; none = all the server offers
	Secret              string
	Auth                string // how the gateway presents the credential: "bearer" or "basic" (the credential is then the password and UserSecret the user name); "" leaves a row's scheme as it is (a new row: bearer)
	UserSecret          string // the name of the secrets row holding the user name of a basic server
	CredPath, CredField string
	ToolClass           string            // the class of the listed Tools: "read" (an ro run may call them), "write" or "dangerous"; "" (the Setup form) touches no class: its per-tool Classes are its only control. Only the listed tools are the class's business: with none listed, classes are left as they are
	Classes             map[string]string // the class of single tools the gateway has seen (the form's control per offered name), by name: read, write or dangerous; nil leaves every class as it is; a name never seen is not this registration's to invent
	AllRuns             bool              // every run that is not a brainstorm gets this server, without an environment or a project slot listing it
	Keeps               bool              // the back end keeps what it is sent for later runs to read: a call carrying one of the run's secret values is refused before it leaves
	Note                string            // the one line ready.md shows for it
	ROStrategy          string            // "" leaves a row's strategy as it is (a new row: gateway_allowlist)
	RequireTools        []string          // nil leaves a row's list as it is (a new row: none); the form and the CLI do not carry it, so editing a note never drops what the ready check requires
}

// CheckName is the one rule for a server's name, held by the Tool servers page, `ao mcp add` and the seed's mcp.json alike (the domain's rule).
func CheckName(name string) error { return integrations.CheckToolServerName(name) }

// save is the registration as the store's write: the domain's server, plus what only the seed and the CLI say (a class for the listed tools, the read-only strategy, the
// required tools). The scope is never said here: a row keeps its own, a new one takes its credential's project (migration 0727). Auth "" keeps the row's scheme.
func (s *Server) save(actor int64, person bool) integrations.ToolServerSave {
	ts := integrations.ToolServer{Name: strings.TrimSpace(s.Name), Transport: integrations.TransportHTTP, URL: strings.TrimSpace(s.URL), Tools: s.Tools, Classes: s.Classes,
		AllRuns: s.AllRuns, Keeps: s.Keeps, Note: s.Note}
	switch {
	case s.CredPath != "" || s.CredField != "":
		ts.Auth = integrations.ToolAuth{Kind: integrations.SignInTemplate, Path: s.CredPath, Field: s.CredField, Cred: s.Secret}
	case s.Auth == "basic":
		ts.Auth = integrations.ToolAuth{Kind: integrations.SignInBasic, Cred: s.Secret, User: s.UserSecret}
	case s.Secret != "":
		ts.Auth = integrations.ToolAuth{Kind: integrations.SignInToken, Cred: s.Secret}
		if s.Auth == "bearer" {
			ts.Auth.User = s.UserSecret // refused by Validate: a user name goes with basic
		}
	default:
		ts.Auth = integrations.ToolAuth{Kind: integrations.SignInNone}
		if s.Auth == "bearer" {
			ts.Auth.User = s.UserSecret
		}
	}
	return integrations.ToolServerSave{Server: ts, By: actor, Person: person, KeepScope: true, KeepScheme: s.Auth == "", ToolClass: s.ToolClass, ROStrategy: s.ROStrategy, RequireTools: s.RequireTools}
}

// Check says in words what is wrong with a registration, or nil: the domain's rule (integrations.ToolServer Validate). It needs no database.
func (s *Server) Check() error {
	switch s.Auth {
	case "", "bearer", "basic":
	default:
		return contract.Refuse(422, "The authentication %q is none of bearer, basic.", s.Auth)
	}
	if s.Auth == "basic" && s.UserSecret == "" {
		return contract.Refuse(422, "A basic server needs the name of the secret that holds the user name.")
	}
	w := s.save(0, true)
	return w.Validate()
}

// Save registers the server for a person: a new row, or the row of that name updated in the columns this registration says (store.ToolServers Save). The row then belongs to that
// person, and the seed leaves it as it is.
func Save(ctx context.Context, q Querier, actor int64, s Server) error {
	_, err := write(ctx, q, actor, s, true)
	return err
}

// Seed registers the server for the system (only the three memory servers, written by `ao memory seed`; a project's mcp.json servers go through pkg/seed, not here): a new row, or the row of that name replaced when no person has saved it since. It reports whether it wrote.
func Seed(ctx context.Context, q Querier, system int64, s Server) (bool, error) {
	return write(ctx, q, system, s, false)
}

func write(ctx context.Context, q Querier, actor int64, s Server, person bool) (bool, error) {
	if err := s.Check(); err != nil {
		return false, err
	}
	r := store.ReposOn(q)
	w := s.save(actor, person)
	_, wrote, err := r.ToolServers().Save(ctx, w)
	if err != nil || !wrote {
		return false, err
	}
	if person {
		if err := r.History().Record(ctx, integrations.HistoryEntry{Actor: actor, Kind: "config", Action: "mcp.saved", Link: "/integrations/tools/" + w.Server.Name,
			Summary: "registered the MCP server " + w.Server.Name + " (" + w.Server.URL + ")"}); err != nil {
			return false, err
		}
	}
	return true, nil
}

// Row is a registered server as `ao mcp` callers and the broker tests read it (ToolClass is not read back: the classes are Seen); the Tool servers page reads store.ToolServers.
type Row struct {
	Server
	ID      int64
	Seen    []Seen // the tools the gateway saw at the last tools/list of a run, with the class each has now (ao.mcp_tools); empty until a run has used the server
	Stdio   bool   // a server that starts inside an environment (mcp.json): listed, not edited here
	Command string
	By      string // who last saved it: a person's name (config-import for a person's server an import loaded), or "seed"
}

// Seen is one tool the back end offered, with its class.
type Seen struct{ Name, Class string }

// List returns every registered server, by name.
func List(ctx context.Context, q Querier) ([]Row, error) {
	rows, err := q.Query(ctx, `SELECT m.id, m.name, m.transport='stdio', coalesce(m.url,''), coalesce(array_to_string(m.command,' '),''), coalesce(m.tools,'{}'), coalesce(sr.name,''), m.auth_scheme, coalesce(us.name,''), coalesce(m.cred_path,''), coalesce(m.cred_field,''),
		m.all_runs, m.keeps, m.note, m.ro_strategy, m.require_tools, CASE WHEN a.id IS NULL OR a.name='system' THEN 'seed' ELSE a.name END
		FROM ao.mcp_servers m LEFT JOIN ao.secret_refs sr ON sr.id=m.rw_secret_ref_id LEFT JOIN ao.secret_refs us ON us.id=m.user_secret_ref_id LEFT JOIN ao.actors a ON a.id=m.written_by WHERE m.removed_at IS NULL ORDER BY m.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.ID, &r.Name, &r.Stdio, &r.URL, &r.Command, &r.Tools, &r.Secret, &r.Auth, &r.UserSecret, &r.CredPath, &r.CredField, &r.AllRuns, &r.Keeps, &r.Note, &r.ROStrategy, &r.RequireTools, &r.By); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i := range out {
		tr, err := q.Query(ctx, `SELECT name, class FROM ao.mcp_tools WHERE server_id=$1 ORDER BY name`, out[i].ID)
		if err != nil {
			return nil, err
		}
		for tr.Next() {
			var t Seen
			if err := tr.Scan(&t.Name, &t.Class); err != nil {
				tr.Close()
				return nil, err
			}
			out[i].Seen = append(out[i].Seen, t)
		}
		if err := tr.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Remove deletes a registration that nothing uses: an environment whose current version lists the server, a run that is going with it, or a project slot that names it keeps it (change those first, in words). Old versions that list it are history and do not hold it.
func Remove(ctx context.Context, q Querier, actor int64, name string) error {
	ts, err := store.ReposOn(q).ToolServers().Get(ctx, name)
	if err != nil {
		return contract.Refuse(404, "There is no MCP server named %q.", name)
	}
	if len(ts.UsedBy) > 0 {
		u := ts.UsedBy[0]
		used := map[integrations.UseKind]string{integrations.UseEnvironment: "the environment " + u.Name, integrations.UseSlot: "the slot " + u.Name + " of the project " + u.Project,
			integrations.UseLiveRun: "the run " + u.Name + " that is going"}[u.Kind]
		return contract.Refuse(409, "%s still uses %s. Change that first.", name, used)
	}
	return Drop(ctx, q, actor, ts.ID, name)
}

// Drop tombstones the registration (its tools' classes stay with the row) and records it: Remove after its checks, and a project's delete for the servers that are its own (pkg/provision Delete).
func Drop(ctx context.Context, q Querier, actor, id int64, name string) error {
	r := store.ReposOn(q)
	if err := r.ToolServers().Drop(ctx, id); err != nil {
		return err
	}
	return r.History().Record(ctx, integrations.HistoryEntry{Actor: actor, Kind: "config", Action: "mcp.removed", Summary: "removed the MCP server " + name, Link: "/integrations/tools"})
}

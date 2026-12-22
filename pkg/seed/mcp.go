package seed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/mcpreg"
	"agent_orchestrator/pkg/store"
)

// A project folder may hold mcp.json: the MCP servers that are the project's TARGET (a site's tools, a notes server) and the slots of the workflow they fill. The product knows no target;
// this file is where one is named (T-GENERIC). Seeding only adds: a server, a secret name, a tool class or a filled slot that exists is left as the GUI has it, and a new tool starts as `write`
// unless the file classes it. The secret VALUES are in the vault, never here.
type secretName struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Field string `json:"field"`
}

type mcpFile struct {
	Servers []struct {
		Name        string            `json:"name"`
		Transport   string            `json:"transport"` // http (default) or stdio
		URL         string            `json:"url"`
		Command     []string          `json:"command"`
		Auth        string            `json:"auth"`       // bearer (default) or basic
		User        *secretName       `json:"user"`       // basic: the user name
		Credential  *secretName       `json:"credential"` // the secret the gateway presents (the password, for basic)
		ROStrategy  string            `json:"ro_strategy"`
		RequireTool []string          `json:"require_tools"`
		Probe       []string          `json:"probe"` // stdio: run once in the env by the readiness check
		Tools       map[string]string `json:"tools"` // tool name -> read | write | dangerous
		Agent       string            `json:"agent"` // the agent that owns the server: granted to its runs with no card only (pkg/domain/environment Compose); empty: a shared server
	} `json:"servers"`
	Slots map[string]string `json:"slots"` // workflow slot -> server name
}

// secret is the id of the credential a server names, made when it is not there. gone: a person removed it (its row is a tombstone), so the seed does not make it again, and the server
// that needs it is not written either.
func (m *mcpFile) secret(ctx context.Context, tx pgx.Tx, s *secretName) (id *int64, gone bool, err error) {
	if s == nil {
		return nil, false, nil
	}
	var live int64
	if removed(ctx, tx, "secret_refs", s.Name) && tx.QueryRow(ctx, `SELECT id FROM ao.secret_refs WHERE name=$1 AND removed_at IS NULL`, s.Name).Scan(&live) != nil {
		return nil, true, nil
	}
	err = tx.QueryRow(ctx, `WITH i AS (INSERT INTO ao.secret_refs(name,bao_path,bao_field) VALUES ($1,$2,$3) ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING RETURNING id) SELECT coalesce((SELECT id FROM i),(SELECT id FROM ao.secret_refs WHERE name=$1 AND removed_at IS NULL))`,
		s.Name, s.Path, s.Field).Scan(&live)
	return &live, false, err
}

// applyProjectServers reads every seed/projects/*/mcp.json. It returns a line per project it changed something for.
func applyProjectServers(ctx context.Context, tx pgx.Tx, root string) ([]string, error) {
	files, _ := filepath.Glob(filepath.Join(root, "projects", "*", "mcp.json"))
	sort.Strings(files)
	var out []string
	for _, f := range files {
		m, err := readMcp(f)
		if err != nil {
			return nil, err
		}
		slug := filepath.Base(filepath.Dir(f))
		added, err := m.apply(ctx, tx, slug)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if added > 0 {
			out = append(out, fmt.Sprintf("project %s: %d server/slot rows from mcp.json", slug, added))
		}
	}
	return out, nil
}

func readMcp(f string) (*mcpFile, error) {
	raw, err := os.ReadFile(f)
	if err != nil {
		return nil, err
	}
	var m mcpFile
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return nil, fmt.Errorf("%s: %w", f, err)
	}
	return &m, nil
}

// apply adds the file's servers and tool classes, and fills the slots of the project (slug; "" for a file that names no project). It returns how many rows it added.
func (m *mcpFile) apply(ctx context.Context, tx pgx.Tx, slug string) (int, error) {
	added := 0
	for _, s := range m.Servers {
		if err := mcpreg.CheckName(s.Name); err != nil {
			return 0, err
		}
		if removed(ctx, tx, "mcp_servers", s.Name) {
			continue
		}
		transport := s.Transport
		if transport == "" {
			transport = "http"
		}
		auth := s.Auth
		if auth == "" {
			auth = "bearer"
		}
		cred, goneCred, err := m.secret(ctx, tx, s.Credential)
		if err != nil {
			return 0, err
		}
		user, goneUser, err := m.secret(ctx, tx, s.User)
		if err != nil {
			return 0, err
		}
		if goneCred || goneUser {
			continue
		}
		strat := s.ROStrategy
		if strat == "" {
			strat = "gateway_allowlist"
		}
		var url, cmd any
		if transport == "http" {
			if url, err = boxURL(s.URL); err != nil {
				return 0, fmt.Errorf("server %s: %w", s.Name, err)
			}
		} else {
			cmd = s.Command
		}
		tag, err := tx.Exec(ctx, `INSERT INTO ao.mcp_servers(name,transport,url,command,rw_secret_ref_id,ro_strategy,require_tools,auth_scheme,user_secret_ref_id,probe,agent_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,(SELECT id FROM ao.agents WHERE name=nullif($11,''))) ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING`,
			s.Name, transport, url, cmd, cred, strat, nz(s.RequireTool), auth, user, nz(s.Probe), s.Agent)
		if err != nil {
			return 0, fmt.Errorf("server %s: %w", s.Name, err)
		}
		added += int(tag.RowsAffected())
		for tool, class := range s.Tools {
			if _, err := tx.Exec(ctx, `INSERT INTO ao.mcp_tools(server_id,name,class,owner_class) SELECT id,$2,$3,true FROM ao.mcp_servers WHERE name=$1 AND removed_at IS NULL ON CONFLICT (server_id,name) DO UPDATE SET owner_class = ao.mcp_tools.owner_class OR ao.mcp_tools.class=EXCLUDED.class`, s.Name, tool, class); err != nil {
				return 0, fmt.Errorf("tool %s: %w", tool, err)
			}
		}
	}
	// the slots of a project that exists: answered only where unanswered, so the project's settings stand
	n, err := m.answerSlots(ctx, tx, slug)
	return added + n, err
}

// answerSlots answers each slot of the file that the project's environment has not answered with the file's server, when that server exists: one new environment version for all of them.
func (m *mcpFile) answerSlots(ctx context.Context, tx pgx.Tx, slug string) (int, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT `+store.ProjectSlotsSQL+` FROM ao.projects p WHERE p.slug=$1`, slug).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	have := environment.Answered(raw)
	set := map[string]environment.SlotAnswer{}
	targets, err := m.seedTarget(ctx, tx, slug)
	if err != nil {
		return 0, err
	}
	for slot, server := range m.Slots {
		var id int64
		if slot == environment.TargetSlot { // answered by the project's targets (seedTarget), not by the environment
			continue
		}
		if have[slot] || tx.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name=$1 AND removed_at IS NULL`, server).Scan(&id) != nil {
			continue
		}
		set[slot] = environment.SlotAnswer{Server: id}
	}
	if len(set) == 0 {
		return targets, nil
	}
	var sys int64
	if err := tx.QueryRow(ctx, sysActor).Scan(&sys); err != nil {
		return 0, err
	}
	v, err := store.ProjectEnvChange(ctx, tx, slug, "", sys, store.EnvChange{Slots: set, Note: "slots of the project's mcp.json (seed)"})
	if err != nil || v == 0 { // a project with no environment of its own answers nothing
		return targets, err
	}
	return targets + len(set), nil
}

// seedTarget makes the file's server the project's one target, when the file fills the slot target with a server that exists and the project has no live target yet (what migration 0740
// made of an old answer of that slot): named after the server, which the agents may change (restore points are the project's connector's). 1 when it made one.
func (m *mcpFile) seedTarget(ctx context.Context, tx pgx.Tx, slug string) (int, error) {
	server := m.Slots[environment.TargetSlot]
	if server == "" {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `INSERT INTO ao.project_targets (project_id, name, may_change, tool_server_id)
		SELECT p.id, left(regexp_replace(lower(s.name), '[^a-z0-9_-]', '-', 'g'), 40), true, s.id
		FROM ao.projects p JOIN ao.envs e ON e.project_id = p.id, ao.mcp_servers s
		WHERE p.slug = $1 AND s.name = $2 AND s.removed_at IS NULL AND NOT EXISTS (SELECT 1 FROM ao.project_targets x WHERE x.project_id = p.id AND x.removed_at IS NULL)`, slug, server)
	return int(tag.RowsAffected()), err
}

// boxURL fills a server address of a seed file from this install's own settings: ${AO_DEPUTY_TOOLS_LISTEN} is where this install's app serves the deputy's tools. An address is
// install state (R24, R25): a port written into the seed would point every install at the first one's.
func boxURL(u string) (string, error) {
	var unknown string
	out := os.Expand(u, func(k string) string {
		if k == "AO_DEPUTY_TOOLS_LISTEN" {
			return DeputyToolsListen()
		}
		unknown = k
		return ""
	})
	if unknown != "" {
		return "", fmt.Errorf("the address %s names ${%s}, which is not a setting the seed fills", u, unknown)
	}
	return out, nil
}

func nz(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

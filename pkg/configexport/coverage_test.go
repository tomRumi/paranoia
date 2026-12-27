package configexport

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// notExported names each config table or column the export leaves out, with the reason. Everything else of a config table must be exported.
var notExported = map[string]string{
	"goals_versions":   "the history of projects.goals, which is exported; the trigger of migration 0010 writes version 1 on import",
	"harness_versions": "an installed harness tree on this box (path, tree hash, contract check); the installer makes it with `ao harness install`, agents name it by harness_name",
	"memory_bindings":  "dropped by migration 0101 (memory mounts are mcp_servers rows); still listed in LG_CONFIG_TABLES",

	"agent_versions.agent_id":         "the file it is in",
	"env_versions.env_id":             "the file it is in",
	"agent_versions.instructions_sha": "recomputed from the text on import",
	"instruction_versions.sha":        "recomputed from the text on import",
	"workflow_versions.graph_sha256":  "recomputed from the graph on import",
	"project_image_versions.sha":      "recomputed from the recipe on import",

	"agent_versions.note":               history,
	"agent_versions.created_at":         history,
	"instruction_versions.note":         history,
	"instruction_versions.created_at":   history,
	"env_versions.note":                 history,
	"env_versions.created_by":           history,
	"env_versions.created_at":           history,
	"env_versions.state_max_mb":         "nothing reads it (PAR-30); the column stays for an app before that",
	"workflow_versions.note":            history,
	"workflow_versions.created_at":      history,
	"project_image_versions.note":       history,
	"project_image_versions.created_by": history,
	"project_image_versions.created_at": history,
	"envs.created_at":                   history,
	"workflows.created_at":              history,
	"projects.created_at":               history,
	"settings.updated_by":               history,
	"settings.updated_at":               history,
	"secret_refs.created_by":            history,
	"skill_sources.written_by":          history,
	"skill_sources.created_at":          history,

	"providers.last_test_at":          status,
	"providers.last_test_ok":          status,
	"providers.last_test_text":        status,
	"providers.last_test_class":       status,
	"providers.last_test_detail":      status,
	"providers.hold_since":            "a provider held at its model limit (pkg/hold): state of this box's running work, not configuration",
	"providers.hold_until":            "a provider held at its model limit (pkg/hold): state of this box's running work, not configuration",
	"providers.hold_timed":            "a provider held at its model limit (pkg/hold): state of this box's running work, not configuration",
	"providers.hold_seen":             "a provider held at its model limit (pkg/hold): state of this box's running work, not configuration",
	"providers.hold_kind":             "a provider held at its model limit (pkg/hold): state of this box's running work, not configuration",
	"mcp_servers.last_check_at":       status,
	"mcp_servers.last_check_ok":       status,
	"mcp_servers.last_check_text":     status,
	"mcp_servers.last_check_class":    status,
	"mcp_servers.last_check_detail":   status,
	"secret_refs.last_used_at":        status,
	"secret_refs.last_used_by":        status,
	"mcp_tools.last_seen_at":          status,
	"skill_sources.head":              status,
	"skill_sources.last_fetch_at":     status,
	"skill_sources.last_fetch_ok":     status,
	"skill_sources.last_fetch_text":   status,
	"skill_sources.last_fetch_class":  status,
	"skill_sources.last_fetch_detail": status,

	"projects.next_card_no": "the card counter: work, not configuration",

	// skills and slot answers live on the env version since migration 0731 (envs/<n>.json skills and slots); the project's columns are the mirror for the binary before it
	"projects.skills":    mirror,
	"projects.mcp_slots": mirror,

	// code hosts (migration 0730): code-hosts/<n>.json, the token and the webhook secret by name; what the last host_check proved is status
	"code_hosts.bot_login":         status,
	"code_hosts.scopes":            status,
	"code_hosts.last_check_at":     status,
	"code_hosts.last_check_ok":     status,
	"code_hosts.last_check_text":   status,
	"code_hosts.last_check_class":  status,
	"code_hosts.last_check_detail": status,
	"code_hosts.written_by":        history,
	"code_hosts.created_at":        history,
	"projects.webhook_ok":          status,
	"projects.webhook_text":        status,
}

const (
	history = "who saved it and when: git holds the history of the files, and only the current version travels"
	status  = "what this box last saw (a test, a check, a use), not configuration"
	mirror  = "the mirror for the old binary, from env_versions (store.MakeEnvCurrent writes it; the import writes the env version and so the mirror)"
)

// config-backend: every column of every config table (LG_CONFIG_TABLES in ci/liveguard.sh: the tables CI never writes on the live instance) is exported or named in notExported with
// its reason. The round trip cannot see a column that is never exported (both sides lack it), so a column a migration adds turns this red until it is exported or named.
// "Exported" means the column's name is in a query that reads its table: a check against forgetting, not a proof of the value (the round trip proves that).
func TestConfigBackendEveryConfigColumnIsExportedOrNamed(t *testing.T) {
	ctx := context.Background()
	lg, err := os.ReadFile("../../ci/liveguard.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^LG_CONFIG_TABLES='([^']+)'`).FindSubmatch(lg)
	if m == nil {
		t.Fatal("ci/liveguard.sh has no LG_CONFIG_TABLES")
	}
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	named := map[string]bool{}
	for _, table := range strings.Split(string(m[1]), "|") {
		rows, err := pool.Query(ctx, `SELECT column_name FROM information_schema.columns WHERE table_schema='ao' AND table_name=$1 ORDER BY ordinal_position`, table)
		if err != nil {
			t.Fatal(err)
		}
		var cols []string
		for rows.Next() {
			var c string
			rows.Scan(&c)
			cols = append(cols, c)
		}
		rows.Close()
		if _, ok := notExported[table]; ok {
			named[table] = true
			continue
		}
		if len(cols) == 0 {
			t.Errorf("LG_CONFIG_TABLES names %s, which is not a table of this schema: name it in notExported with the reason", table)
		}
		for _, c := range cols {
			if _, ok := notExported[table+"."+c]; ok {
				named[table+"."+c] = true
			} else if !exported(table, c) {
				t.Errorf("%s.%s is neither exported nor named in notExported: export it, or name it with the reason it is not configuration", table, c)
			}
		}
	}
	for k := range notExported {
		if !named[k] {
			t.Errorf("notExported names %s, which is not a config table or column (any more): remove it", k)
		}
	}
}

// exported says whether a query that reads ao.<table> names column.
func exported(table, column string) bool {
	tab := regexp.MustCompile(`\bao\.` + table + `\b`)
	col := regexp.MustCompile(`\b` + column + `\b`)
	for _, q := range queries {
		if tab.MatchString(q) && col.MatchString(q) {
			return true
		}
	}
	return false
}

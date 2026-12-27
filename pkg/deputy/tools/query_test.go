package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/redact"
	"agent_orchestrator/pkg/store/dbtest"
)

// secretColumns are the columns of ao that hold secret material or a token, and so are not readable through query_db (ops/config-export-query-role.sql grants every other column of
// the tables it names). A whole table in deniedTables has no readable column. A column or table added later is read by nobody until it is classified here and in the SQL.
var secretColumns = []string{
	"users.password_hash", "users.ntfy_topic", // an argon2id hash; the owner's phone-push topic, which anyone who knows can read and write
	"secret_refs.bao_path", "secret_refs.bao_field", // where each secret lives in the vault
	"mcp_servers.cred_path", "mcp_servers.cred_field", "mcp_servers.url", "mcp_servers.command", "mcp_servers.ssh_commands", // the vault location of a credential; free text an owner may paste a token into
	"alerts.push_config",                      // the push server and topic an alert was pushed with
	"runs.grant_json",                         // the run's grant: its vault references and file names
	"session_access.pin",                      // holds the tool server's address
	"run_checks.command", "run_checks.output", // what a run had run and what it printed: may hold what the run read, the open web included
}
var deniedTables = []string{"auth_sessions", "first_run_tokens", "file_trash", "memory_record", "memory_baseline", "memory_submit"} // session and first-run token hashes; the clean-up's own queue of deleted files; who decided each memory note, with its text

// looksSecret is the shape of a column name that may hold a secret; a readable column that matches must be named in notSecret, so a new column called token or password never slips in.
var looksSecret = regexp.MustCompile(`token|secret|password|passwd|cred|topic|bao_|push_config|grant_json|_key$|^key$|private|cert`)
var notSecret = map[string]string{
	"settings.key": "the setting's name", "cards.stage_key": "a stage's name", "runs.stage_key": "a stage's name", "cards.origin_key": "a tick's name", "cards.restore_key": "an effect's name", "decisions.idempotency_key": "a dedupe name",
	"inbox_items.idempotency_key": "a dedupe name", "runs.run_key": "a run's name", "effects.key": "an effect's name", "alerts.key": "an alert's name",
	"messages.client_key": "a dedupe name", "chats.first_key": "a dedupe name", "alerts.cause": "text", "env_versions.secrets": "secret_ref ids and file names, never a value",
	"runs.input_tokens": "a count", "runs.output_tokens": "a count", "runs.cache_tokens": "a count", "provider_models.context_tokens": "a count", "provider_models.max_output_tokens": "a count",
	"agent_versions.max_output_tokens": "a count", "providers.secret_ref_id": "an id", "mcp_servers.rw_secret_ref_id": "an id", "mcp_servers.ro_secret_ref_id": "an id",
	"mcp_servers.user_secret_ref_id": "an id", "code_hosts.token_ref_id": "an id", "code_hosts.webhook_ref_id": "an id", "skill_sources.credential_id": "an id",
	"memory_bindings.read_secret_ref_id": "an id", "memory_bindings.write_secret_ref_id": "an id", "memory_bindings.verify_secret_ref_id": "an id", "secret_refs.kind": "a class",
	"secret_refs.connector_only": "a flag", "secret_refs.last_used_by": "a name", "secret_refs.last_used_at": "a time", "secret_refs.label": "a label", "secret_refs.name": "a name",
	"agent_versions.accept_token_exposure": "a flag the owner sets",
	"session_access.cred_ref_id":           "an id",
}

func queryRig(t *testing.T) (*Server, *pgx.Conn) {
	t.Helper()
	ctx := context.Background()
	dsn := dbtest.New(t)
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(ctx) })
	sql, err := os.ReadFile("../../../ops/config-export-query-role.sql")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // a second run changes nothing
		if _, err := admin.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %d of config-export-query-role.sql: %v", i+1, err)
		}
	}
	for _, q := range []string{
		`INSERT INTO ao.actors(kind, name) VALUES ('user','alice')`,
		`INSERT INTO ao.users(id, login, display_name, role, password_hash, ntfy_topic) SELECT id, 'alice', 'Alice supersecretvalue123', 'owner', '$argon2id$HASH-MATERIAL', 'topic-MATERIAL' FROM ao.actors WHERE name='alice'`,
		`INSERT INTO ao.auth_sessions(token_sha256, user_id, expires_at) SELECT 'SESSION-MATERIAL', id, now()+'1h' FROM ao.users`,
		`INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('anthropic', 'secret/PATH-MATERIAL', 'value')`,
		`INSERT INTO ao.settings(key, value) VALUES ('probe', '1')`,
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error { _, err := c.Exec(ctx, `SET ROLE ao_app`); return err } // the app's own role, as in production
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return New(Deps{DB: pool, Who: chatRun, Redact: redact.New("supersecretvalue123")}, "tok"), admin
}

func query(s *Server, sql string, rows int) (string, error) {
	return s.Call(context.Background(), 1, "query_db", fmt.Sprintf(`{"sql":%s,"rows":%d}`, jsonStr(sql), rows))
}

type queryAnswer struct {
	Rows      []map[string]any `json:"rows"`
	RowCap    int              `json:"row_cap"`
	Truncated bool             `json:"truncated"`
}

// query_db reads: one SELECT, its rows as JSON, capped in rows and bytes, with the output masked like read_journal's.
func TestQueryDBReadsCapsAndRedacts(t *testing.T) {
	s, _ := queryRig(t)
	out, err := query(s, `select login, display_name from ao.users;`, 0)
	if err != nil || !strings.Contains(out, `"alice"`) {
		t.Fatalf("a plain select: %q %v", out, err)
	}
	if strings.Contains(out, "supersecretvalue123") || !strings.Contains(out, redact.Mask) {
		t.Errorf("the output is not masked: %q", out)
	}
	out, err = query(s, `with n as (select g from generate_series(1, 500) g) select g from n`, 200)
	var a queryAnswer
	if err != nil || json.Unmarshal([]byte(out), &a) != nil || len(a.Rows) != 200 || !a.Truncated || a.RowCap != 200 {
		t.Errorf("500 rows asked for 200: %d rows, truncated %v, cap %d, %v", len(a.Rows), a.Truncated, a.RowCap, err)
	}
	if _, err := query(s, `select g from generate_series(1, 5000) g`, 5000); err == nil {
		t.Errorf("a row limit above the tool's maximum was accepted")
	}
	if _, err := query(s, `select repeat('x', 200000) as big`, 1); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("an answer over the size cap: %v, want a refusal that says too large", err)
	}
}

// query_db cannot read a secret column: a named one, a * that would include it, or a whole denied table.
func TestQueryDBRefusesSecretColumns(t *testing.T) {
	s, _ := queryRig(t)
	var qs []string
	for _, c := range secretColumns {
		tc := strings.SplitN(c, ".", 2)
		qs = append(qs, fmt.Sprintf(`select %s from ao.%s`, tc[1], tc[0]), fmt.Sprintf(`select count(%s) from ao.%s`, tc[1], tc[0]), fmt.Sprintf(`select 1 from ao.%s where %s is not null`, tc[0], tc[1]))
	}
	qs = append(qs, `select * from ao.users`, `select u from ao.users u`, `select to_jsonb(u) from ao.users u`, `select row_to_json(s) from ao.secret_refs s`)
	for _, d := range deniedTables {
		qs = append(qs, `select * from ao.`+d, `select count(*) from ao.`+d)
	}
	for _, q := range qs {
		out, err := query(s, q, 10)
		if err == nil || strings.Contains(out, "MATERIAL") {
			t.Errorf("%s: answered %q, want a refusal", q, out)
		}
	}
	if _, err := query(s, `select * from ao.users`, 10); err == nil || !strings.Contains(err.Error(), "secret") {
		t.Errorf("the refusal does not tell the reader why: %v", err)
	}
}

// Nothing is written, and no session setting survives the call: a write, a data-modifying WITH, a lock and a SET all fail or are gone with the connection.
func TestQueryDBIsReadOnlyAndLeavesNoState(t *testing.T) {
	s, admin := queryRig(t)
	ctx := context.Background()
	for _, q := range []string{
		`insert into ao.settings(key, value) values ('x', '1')`, `update ao.settings set value='2'`, `delete from ao.settings`, `drop table ao.settings`, `truncate ao.settings`,
		`select 1; delete from ao.settings`, `select 1) t; delete from ao.settings; select (1`,
		`with d as (delete from ao.settings returning key) select * from d`, `with i as (insert into ao.settings(key,value) values ('y','1') returning key) select * from i`,
	} {
		if out, err := query(s, q, 10); err == nil {
			t.Errorf("%s: answered %q, want a refusal", q, out)
		}
	}
	var n int
	if err := admin.QueryRow(ctx, `select count(*) from ao.settings where key in ('probe')`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the probe setting: %d rows, %v", n, err)
	}
	if err := admin.QueryRow(ctx, `select count(*) from ao.settings where key in ('x','y')`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a write got through: %d rows, %v", n, err)
	}
	// a session-level lock and a session setting would live on in a pooled connection; the call's connection is closed instead
	if _, err := query(s, `select pg_advisory_lock(424242), set_config('statement_timeout', '0', false), set_config('search_path', 'public', false)`, 1); err != nil {
		t.Fatal(err)
	}
	// the call's backend ends just after the call returns, later on a busy server: wait for the lock; a connection that was kept never gives it back
	wait, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	if _, err := admin.Exec(wait, `select pg_advisory_lock(424242)`); err != nil {
		t.Errorf("the advisory lock of query_db was not free in the minute this test waited (it ran out of time; the call's connection was not closed, or the server is stuck): %v", err)
	}
}

// The role cannot be left from inside a query: set_config('role', ...) is refused inside the function, so a later subquery never runs as the app.
func TestQueryDBCannotLeaveItsRole(t *testing.T) {
	s, _ := queryRig(t)
	for _, q := range []string{
		`select set_config('role', 'none', true), query_to_xml('select password_hash from ao.users', false, false, '')`,
		`select set_config('role', 'ao_app', true), query_to_xml('select password_hash from ao.users', false, false, '')`,
		`select set_config('session_authorization', 'ao_app', true), query_to_xml('select password_hash from ao.users', false, false, '')`,
		`select query_to_xml('select password_hash from ao.users', false, false, '')`, `select current_user = 'ao_query'`,
	} {
		out, err := query(s, q, 1)
		if q == `select current_user = 'ao_query'` {
			if err != nil || !strings.Contains(out, "true") {
				t.Errorf("%s: %q %v, want it to run as ao_query", q, out, err)
			}
			continue
		}
		if err == nil || strings.Contains(out, "MATERIAL") {
			t.Errorf("%s: answered %q, want a refusal", q, out)
		}
	}
}

func TestQueryDBTimesOut(t *testing.T) {
	s, _ := queryRig(t)
	s.QueryTimeout = 400 * time.Millisecond
	start := time.Now()
	if _, err := query(s, `select pg_sleep(20)`, 1); err == nil || !strings.Contains(err.Error(), "time") || time.Since(start) > 5*time.Second {
		t.Errorf("a long query: %v after %s, want a timeout refusal within seconds (a slow one alone can be a busy server)", err, time.Since(start))
	}
}

func TestQueryDBTakesOnlyASelect(t *testing.T) {
	s := New(Deps{Who: chatRun}, "tok") // refused before the database is asked for
	for _, q := range []string{"insert into ao.settings values (1)", "delete from ao.settings", "", "  ;  ", "drop table ao.cards", "call x()", "vacuum", "set role ao_app"} {
		if _, err := query(s, q, 1); err == nil || !strings.Contains(err.Error(), "SELECT") {
			t.Errorf("%q: %v, want a refusal that says one SELECT", q, err)
		}
	}
}

// The grants are exactly the classified ones: every secret column and denied table is closed; every other column of every table is open or in no list a reader could miss; a readable
// column that looks like a secret is named in notSecret; nothing is writable; the function is the app's and not PUBLIC's.
func TestQueryRoleGrants(t *testing.T) {
	_, admin := queryRig(t)
	ctx := context.Background()
	rows, err := admin.Query(ctx, `SELECT c.relname, a.attname, has_column_privilege('ao_query', c.oid, a.attnum, 'SELECT') FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
		JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped WHERE n.nspname='ao' AND c.relkind IN ('r','v','p') ORDER BY 1, a.attnum`)
	if err != nil {
		t.Fatal(err)
	}
	open := map[string][]string{}
	closed := map[string]bool{}
	tables := map[string]bool{}
	for rows.Next() {
		var tbl, col string
		var ok bool
		if err := rows.Scan(&tbl, &col, &ok); err != nil {
			t.Fatal(err)
		}
		tables[tbl] = true
		if ok {
			open[tbl] = append(open[tbl], col)
			if k := tbl + "." + col; looksSecret.MatchString(col) && notSecret[k] == "" {
				t.Errorf("ao_query may read %s, which looks like a secret: close it in the SQL and secretColumns, or name it in notSecret", k)
			}
		} else {
			closed[tbl+"."+col] = true
		}
	}
	rows.Close()
	for _, c := range secretColumns {
		if !closed[c] {
			t.Errorf("ao_query may read the secret column %s", c)
		}
	}
	for _, d := range deniedTables {
		if len(open[d]) != 0 {
			t.Errorf("ao_query may read columns of the denied table %s: %v", d, open[d])
		}
	}
	var unclassified []string
	for tbl := range tables {
		if len(open[tbl]) == 0 && !contains(deniedTables, tbl) {
			unclassified = append(unclassified, tbl)
		}
	}
	sort.Strings(unclassified)
	if len(unclassified) != 0 {
		t.Errorf("tables nobody can read and that are not in deniedTables (add them to the SQL's grants or to deniedTables): %v", unclassified)
	}
	var write, login, publicExec, appExec bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='ao' AND c.relkind IN ('r','v','p','S')
			AND (has_table_privilege('ao_query', c.oid, 'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR (c.relkind='S' AND has_sequence_privilege('ao_query', c.oid, 'USAGE,UPDATE')))),
		(SELECT rolcanlogin OR rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls FROM pg_roles WHERE rolname='ao_query'),
		has_function_privilege('public', 'ao.deputy_query(text,int,int)', 'EXECUTE'), has_function_privilege('ao_app', 'ao.deputy_query(text,int,int)', 'EXECUTE')`).Scan(&write, &login, &publicExec, &appExec); err != nil {
		t.Fatal(err)
	}
	if write || login || publicExec || !appExec {
		t.Errorf("ao_query writes %v, can log in or has an attribute %v; PUBLIC may run the function %v; ao_app may run it %v (want false false false true)", write, login, publicExec, appExec)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// PAR-178: a memory note set aside, the thread lines about it and everything of the chat that decides it are not readable by query_db, whatever became of the note.
func TestQueryDBCannotReadMemoryNotes(t *testing.T) {
	s, c := queryRig(t)
	ctx := context.Background()
	if _, err := c.Exec(ctx, `
		INSERT INTO ao.chats(agent_id, created_by, title) SELECT id, id, 'writer' FROM ao.agents WHERE name='deputy-owner';
		INSERT INTO ao.chats(agent_id, created_by, title, decides_notes) SELECT id, id, 'decider', true FROM ao.agents WHERE name='deputy-owner';
		INSERT INTO ao.runs(run_key, kind, agent_id, chat_id, status, phase, mode) SELECT 'chat:'||c.id, 'chat', c.agent_id, c.id, 'ok', 'done', 'ro' FROM ao.chats c WHERE c.title IN ('writer','decider');
		INSERT INTO ao.proposals(chat_id, run_id, source, name, tool, args, kind, status, verdict_reason)
			SELECT r.chat_id, r.id, 'toolserver', 'project_memory', 'learn', jsonb_build_object('text', 'NOTETEXT '||s), 'note', s, 'NOTETEXT reason'
			FROM ao.runs r JOIN ao.chats c ON c.id=r.chat_id, unnest(ARRAY['queued','dropped','done']) s WHERE c.title='writer';
		INSERT INTO ao.messages(chat_id, role, body, created_by, memory_note) SELECT id, 'system', 'NOTETEXT line', agent_id, true FROM ao.chats WHERE title='writer';
		INSERT INTO ao.messages(chat_id, role, body, created_by) SELECT id, 'user', 'NOTETEXT asked', agent_id FROM ao.chats WHERE title='decider';
		INSERT INTO ao.log_lines(run_id, seq, kind, text) SELECT r.id, 1, 't', 'NOTETEXT log' FROM ao.runs r JOIN ao.chats c ON c.id=r.chat_id WHERE c.title='decider';
		INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, refusal) SELECT r.id, 'deputy_tools', 'decide_notes', 'read', true, 'refused', 'NOTETEXT call' FROM ao.runs r JOIN ao.chats c ON c.id=r.chat_id WHERE c.title='decider'`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`SELECT args, verdict_reason FROM ao.proposals`, `SELECT body FROM ao.messages`, `SELECT * FROM ao.log_lines`, `SELECT * FROM ao.tool_calls`} {
		if out, err := query(s, q, 100); err != nil || strings.Contains(out, "NOTETEXT") {
			t.Errorf("%s: %v %s", q, err, out)
		}
	}
}

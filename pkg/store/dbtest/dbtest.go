// Package dbtest gives a test its own migrated database on the CI Postgres (AO_TEST_DSN, a superuser connection).
// A missing database is a failure, never a skip (design v3 §5: a laptop must not get a false green); AO_ALLOW_NO_DB=1 is the one explicit way to skip them.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/migrations"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/store"
)

// templateLock is the first key of the advisory lock a test process holds on the name of its migrated template for as long as it lives.
const templateLock = 727098

// template is the migrated database every New of this process copies. conn holds the lock, so it is never closed.
var template struct {
	once sync.Once
	name string
	conn *pgx.Conn
	err  error
}

var marked sync.Map

// Parallel lets a top-level test run beside the others of its package. It is safe to call again and does nothing in a subtest. A test that builds a world must use it, never
// t.Parallel(): the world's helper calls it too, and Go panics on a second t.Parallel().
func Parallel(t testing.TB) {
	tt, ok := t.(*testing.T)
	if !ok || strings.Contains(tt.Name(), "/") {
		return
	}
	if _, done := marked.LoadOrStore(tt, true); !done {
		tt.Parallel()
	}
}

// New gives the test a database with the roles of production, migrated as the app binary does it (a copy of one the process migrated once), and returns its DSN. It is dropped when
// the test ends.
func New(t testing.TB) string {
	t.Helper()
	admin := os.Getenv("AO_TEST_DSN")
	if admin == "" {
		if os.Getenv("AO_ALLOW_NO_DB") == "1" {
			t.Skip("AO_TEST_DSN not set: no database tests (AO_ALLOW_NO_DB=1)")
		}
		t.Fatal("AO_TEST_DSN is not set, and the database is required here (ci/offbox/test.sh brings one; AO_ALLOW_NO_DB=1 skips the database tests)")
	}
	ctx := context.Background()
	b := make([]byte, 5)
	rand.Read(b)
	name := "t_" + hex.EncodeToString(b)
	c, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	sweep(ctx, c)
	template.once.Do(func() { template.name, template.conn, template.err = newTemplate(ctx, admin) })
	if template.err != nil {
		t.Fatal(template.err)
	}
	if err := create(ctx, c, name, template.name); err != nil {
		t.Fatal(err)
	}
	c.Exec(ctx, `COMMENT ON DATABASE `+name+` IS 'dbtest `+fmt.Sprint(time.Now().Unix())+` `+template.name+`'`)
	dsn := dsnOf(admin, name)
	t.Cleanup(func() {
		d, err := pgx.Connect(ctx, admin)
		if err == nil {
			d.Exec(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
			d.Close(ctx)
		}
	})
	return dsn
}

// create makes the database name, empty or as a copy of from, and lets ao_owner create in it (a grant on a database is not copied).
func create(ctx context.Context, c *pgx.Conn, name, from string) error {
	q := `CREATE DATABASE ` + name
	if from != "" {
		q += ` TEMPLATE ` + from
	}
	if _, err := c.Exec(ctx, q); err != nil {
		return err
	}
	_, err := c.Exec(ctx, `GRANT CREATE ON DATABASE `+name+` TO ao_owner`)
	return err
}

func dsnOf(admin, name string) string {
	cfg, _ := pgx.ParseConfig(admin)
	return fmt.Sprintf("host=%s port=%d user=%s dbname=%s", cfg.Host, cfg.Port, cfg.User, name)
}

// newTemplate makes the roles and the migrated database of this process. The returned connection holds the lock on its name, taken before the database exists, so no other
// process's sweep can drop it while this one lives.
func newTemplate(ctx context.Context, admin string) (string, *pgx.Conn, error) {
	b := make([]byte, 5)
	rand.Read(b)
	name := "tp_" + hex.EncodeToString(b)
	c, err := pgx.Connect(ctx, admin)
	if err != nil {
		return "", nil, err
	}
	if _, err := c.Exec(ctx, `SELECT pg_advisory_lock($1::int, hashtext($2))`, templateLock, name); err != nil {
		return "", nil, err
	}
	if _, err := c.Exec(ctx, `SELECT pg_advisory_lock(727099)`); err != nil {
		return "", nil, err
	}
	for _, r := range []string{"ao_owner NOLOGIN", "ao_app LOGIN", "ao_broker LOGIN"} {
		if _, err := c.Exec(ctx, fmt.Sprintf(`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='%s') THEN CREATE ROLE %s; END IF; END $$`, strings.Fields(r)[0], r)); err != nil {
			return "", nil, err
		}
	}
	if _, err := c.Exec(ctx, `SELECT pg_advisory_unlock(727099)`); err != nil {
		return "", nil, err
	}
	// for the log of a check: whether the server it ran on was set up for tests (ci/offbox/summary.py prints this line once)
	var set string
	if err := c.QueryRow(ctx, `SELECT format('fsync=%s synchronous_commit=%s full_page_writes=%s max_connections=%s', current_setting('fsync'), current_setting('synchronous_commit'), current_setting('full_page_writes'), current_setting('max_connections'))`).Scan(&set); err != nil {
		return "", nil, err
	}
	fmt.Fprintf(os.Stderr, "dbtest: server %s\n", set)
	if err := create(ctx, c, name, ""); err != nil {
		return "", nil, err
	}
	if _, err := store.Migrate(ctx, dsnOf(admin, name), migrations.FS); err != nil {
		return "", nil, fmt.Errorf("dbtest: the template database: %w", err)
	}
	return name, c, nil
}

// sweepTemplates drops the templates whose process has ended (its lock is then free), and before each one the test databases that process left: an interrupted run of tests
// side by side leaves many, enough to fill the disk of a small throwaway Postgres.
func sweepTemplates(ctx context.Context, c *pgx.Conn) {
	rows, err := c.Query(ctx, `SELECT datname FROM pg_database WHERE datname LIKE 'tp\_%'`)
	if err != nil {
		return
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, n := range names {
		var free bool
		if c.QueryRow(ctx, `SELECT pg_try_advisory_lock($1::int, hashtext($2))`, templateLock, n).Scan(&free) != nil || !free {
			continue
		}
		dropAll(ctx, c, `SELECT datname FROM pg_database WHERE datname LIKE 't\_%' AND split_part(shobj_description(oid,'pg_database'), ' ', 3) = $1`, n)
		c.Exec(ctx, `DROP DATABASE IF EXISTS `+pgx.Identifier{n}.Sanitize()+` WITH (FORCE)`)
		c.Exec(ctx, `SELECT pg_advisory_unlock($1::int, hashtext($2))`, templateLock, n)
	}
}

// sweep drops the test databases that an earlier run left behind (a test killed by a timeout, a mutant stopped half way). The CI Postgres is shared by
// every worker and a database is about 9 MB, so a leak adds up (on the old 256 MB tmpfs it stopped the server, twice): every database made here carries its creation time, and one
// older than 20 minutes belongs to nobody (no test runs that long on this server; the long runs use a Postgres of their own, ci/engine/pg.sh).
func sweep(ctx context.Context, c *pgx.Conn) {
	sweepTemplates(ctx, c)
	dropAll(ctx, c, `SELECT d.datname FROM pg_database d WHERE d.datname LIKE 't\_%' AND substring(shobj_description(d.oid,'pg_database') from '^dbtest ([0-9]+)')::bigint < $1`, time.Now().Add(-20*time.Minute).Unix())
}

// dropAll drops every database whose name the query returns.
func dropAll(ctx context.Context, c *pgx.Conn, query string, arg any) {
	rows, err := c.Query(ctx, query, arg)
	if err != nil {
		return
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, n := range names {
		c.Exec(ctx, `DROP DATABASE IF EXISTS `+pgx.Identifier{n}.Sanitize()+` WITH (FORCE)`)
	}
}

// InsertRun adds a card (number `no`, in project demo) and a live run on it for the agent "engineer", the way the engine writes one, and returns the run's id and the card's id. The run
// uses the provider named `provider` (the seeded one when empty) The database must have been seeded (pkg/seed).
func InsertRun(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, key, mode, provider string, no int) (run, card int64, err error) {
	if err = db.QueryRow(ctx, `INSERT INTO ao.cards(project_id,no,title,stage_key,created_by) SELECT p.id,$1::int,'dbtest card '||$1::text,'build',(SELECT id FROM ao.actors WHERE name='system') FROM ao.projects p WHERE slug='demo' RETURNING id`, no).Scan(&card); err != nil {
		return
	}
	err = db.QueryRow(ctx, `INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
		SELECT $1,'step',c.project_id,c.id,a.id,'n3','build',1,'work','starting',$2,a.current_version_id,(SELECT id FROM ao.workflow_versions LIMIT 1),
		coalesce((SELECT current_version_id FROM ao.envs WHERE project_id=c.project_id),(SELECT id FROM ao.env_versions LIMIT 1)),'sha256:x',
		(SELECT id FROM ao.harness_versions LIMIT 1),(SELECT id FROM ao.providers WHERE $3::text='' OR name=$3::text ORDER BY id DESC LIMIT 1),'fake-model','low',$1
		FROM ao.agents a, ao.cards c WHERE a.name='engineer' AND c.id=$4 RETURNING id`, key, mode, provider, card).Scan(&run)
	return
}

// EndRun ends the run dbtest.InsertRun made, as the engine does: with status, the harness's exit code, a reason and the time it ended. An ok run carries no fail tag.
func EndRun(t testing.TB, ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, run int64, status string, exit int, at time.Time) {
	t.Helper()
	if _, err := db.Exec(ctx, `UPDATE ao.runs SET status=$2, fail_tag=CASE WHEN $2='ok' THEN NULL ELSE 'INFRA' END, exit_code=$3::int, reason=CASE WHEN $2='ok' THEN NULL ELSE 'ended with exit '||$3::int::text END, ended_at=$4 WHERE id=$1`, run, status, exit, at); err != nil {
		t.Fatal(err)
	}
}

// Project inserts a project with insert (an INSERT INTO ao.projects ... RETURNING id whose workflow_id is the template's id) and gives it its own copy of the workflow template
// and of the template env, in one transaction, as provision and the seed do (design fn-projenv 2, 11: a project points only at its own workflow and has its own env, both checked
// at commit).
func Project(t testing.TB, ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, template, insert string, args ...any) int64 {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var id int64
	if err := tx.QueryRow(ctx, insert, args...).Scan(&id); err != nil {
		t.Fatalf("%s: %v", insert, err)
	}
	if _, err := store.GiveProjectWorkflow(ctx, tx, id, template, 0); err != nil {
		t.Fatal(err)
	}
	tpl, by, err := templateEnv(ctx, tx)
	if err == nil {
		_, err = store.GiveProjectEnv(ctx, tx, id, tpl, by)
	}
	if err != nil {
		t.Fatalf("the env of the project: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

// templateEnv is the template env and an actor to write in the name of: the seed's (system) when the database is seeded, else (a store test on migrations only) a minimal
// template made here, as the seed would make one.
func templateEnv(ctx context.Context, tx pgx.Tx) (tpl, by int64, err error) {
	if err = tx.QueryRow(ctx, `SELECT coalesce((SELECT id FROM ao.actors WHERE name='system'), (SELECT min(id) FROM ao.actors), 0)`).Scan(&by); err != nil {
		return 0, 0, err
	}
	if by == 0 {
		if err = tx.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','system') RETURNING id`).Scan(&by); err != nil {
			return 0, 0, err
		}
	}
	if tpl, err = store.TemplateEnv(ctx, tx); err != pgx.ErrNoRows {
		return tpl, by, err
	}
	if err = tx.QueryRow(ctx, `INSERT INTO ao.envs(name,description,kind) VALUES ('template','test template','template') RETURNING id`).Scan(&tpl); err != nil {
		return 0, 0, err
	}
	_, err = tx.Exec(ctx, `WITH v AS (INSERT INTO ao.env_versions(env_id,version,image_ref,image_digest,created_by) VALUES ($1,1,'localhost/test','sha256:test',$2) RETURNING id)
		UPDATE ao.envs SET current_version_id=(SELECT id FROM v) WHERE id=$1`, tpl, by)
	return tpl, by, err
}

// UnownEnvs plants a corruption the data refuses (migration 0705: a project that is not archived has its env): the envs whose project matches projectWhere (SQL on ao.projects p)
// lose their owner, with 0705's check held off for this one transaction. It is for tests of the code that still reads such a state defensively; it returns the envs' ids.
func UnownEnvs(t testing.TB, ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, projectWhere string) (ids []int64) {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `ALTER TABLE ao.envs DISABLE TRIGGER envs_keep_owner`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `UPDATE ao.envs e SET kind='retired', project_id=NULL FROM ao.projects p WHERE e.project_id=p.id AND (`+projectWhere+`) RETURNING e.id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	if _, err := tx.Exec(ctx, `ALTER TABLE ao.envs ENABLE TRIGGER envs_keep_owner`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return ids
}

// User adds a person who can sign in: an actor and a user with the role (owner, member) and the password hash given (core.HashPassword; dbtest cannot import web/core).
func User(t testing.TB, ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, login, role, hash string) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user',$1) RETURNING id`, login).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,$2,$2,$3,$4) RETURNING id`, id, login, role, hash).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// NewProject is Project for a test that needs a project and nothing of its workflow: a template workflow w (made once) and a project slug of it, with its own workflow and env.
func NewProject(t testing.TB, ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, slug string) int64 {
	t.Helper()
	if _, err := db.Exec(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	return Project(t, ctx, db, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ($1,upper(left(replace($1,'-',''),6)),'x',(SELECT id FROM ao.workflows WHERE slug='w')) RETURNING id`, slug)
}

// Connector gives the project a connector configured by hand: projects.connector (connector "" = none) and its whole connector_config (JSON), as the Settings page saves them.
func Connector(t testing.TB, ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, slug, connector, config string) {
	t.Helper()
	if _, err := db.Exec(ctx, `UPDATE ao.projects SET connector=nullif($2,''), connector_config=$3::jsonb WHERE slug=$1`, slug, connector, config); err != nil {
		t.Fatal(err)
	}
}

// ConnectorSecret makes the project's connector config name the secret (secrets: {env: name}, as the Settings page writes it); name "" takes the line out.
func ConnectorSecret(t testing.TB, ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, slug, env, name string) {
	t.Helper()
	q := `UPDATE ao.projects SET connector_config = connector_config || jsonb_build_object('secrets', jsonb_build_object($2::text, $3::text)) WHERE slug=$1`
	if name == "" {
		q = `UPDATE ao.projects SET connector_config = connector_config - 'secrets' WHERE slug=$1 AND $2::text IS NOT NULL AND $3::text IS NOT NULL`
	}
	if _, err := db.Exec(ctx, q, slug, env, name); err != nil {
		t.Fatal(err)
	}
}

// Setting writes a row of ao.settings (raw is its JSON value), replacing one that is there.
func Setting(t testing.TB, ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, key, raw string) {
	t.Helper()
	if _, err := db.Exec(ctx, `INSERT INTO ao.settings(key,value) VALUES ($1,$2::jsonb) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`, key, raw); err != nil {
		t.Fatal(err)
	}
}

// Harness installs a current harness version whose manifest accepts the sign-in kinds auth (a JSON list), proven (contract_ok_at) or not.
func Harness(t testing.TB, ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, name, version, auth string, proven bool) {
	t.Helper()
	if _, err := db.Exec(ctx, `UPDATE ao.harness_versions SET is_current=false WHERE name=$1`, name); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO ao.harness_versions(name,version,path,tree_sha256,manifest,is_current,contract_ok_at) VALUES ($1,$2,'/x','sha',jsonb_build_object('name',$1::text,'auth',$3::jsonb),true,CASE WHEN $4 THEN now() END)`,
		name, version, auth, proven); err != nil {
		t.Fatal(err)
	}
}

// AgentVersion gives the agent (made when it does not exist) a version on the provider's model, as the agent config editor saves one, by the actor by.
func AgentVersion(t testing.TB, ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, agent, provider, model string, by int64) {
	t.Helper()
	if _, err := db.Exec(ctx, `WITH a AS (INSERT INTO ao.actors(kind,name) SELECT 'agent',$1 WHERE NOT EXISTS (SELECT 1 FROM ao.agents WHERE name=$1) RETURNING id)
		INSERT INTO ao.agents(id,name,move_role) SELECT id,$1,'engineer' FROM a`, agent); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO ao.agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,effort,harness_name,created_by,permissions)
		SELECT a.id,(SELECT coalesce(max(version),0)+1 FROM ao.agent_versions WHERE agent_id=a.id),'work','sha',p.id,$3,'low','fake',$4,'{}' FROM ao.agents a, ao.providers p WHERE a.name=$1 AND p.name=$2`,
		agent, provider, model, by); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `UPDATE ao.agents a SET current_version_id=(SELECT max(id) FROM ao.agent_versions WHERE agent_id=a.id) WHERE a.name=$1`, agent); err != nil { // a saved version is the current one
		t.Fatal(err)
	}
}

// EnvServers makes the current version of the project's environment list exactly the named tool servers (env_versions.mcp_server_ids), as a saved version would.
func EnvServers(t testing.TB, ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, slug string, servers ...string) {
	t.Helper()
	if servers == nil {
		servers = []string{}
	}
	tag, err := db.Exec(ctx, `UPDATE ao.env_versions SET mcp_server_ids=coalesce((SELECT array_agg(id ORDER BY id) FROM ao.mcp_servers WHERE name = ANY($2)),'{}')
		WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=(SELECT id FROM ao.projects WHERE slug=$1))`, slug, servers)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the environment of %s lists %v: %v", slug, servers, err)
	}
}

// SeenTools records tool names of a server as the gateway records a run's tools/list (ao.mcp_tools; a new name is classed write).
func SeenTools(t testing.TB, ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, server string, tools ...string) {
	t.Helper()
	if _, err := db.Exec(ctx, `INSERT INTO ao.mcp_tools(server_id,name) SELECT id, n FROM ao.mcp_servers, unnest($2::text[]) n WHERE name=$1 ON CONFLICT DO NOTHING`, server, tools); err != nil {
		t.Fatal(err)
	}
}

// ProjectSkills makes the project's environment list exactly these skills (env_versions.skills), as a new version, as `ao skills seed` does.
func ProjectSkills(t testing.TB, ctx context.Context, db store.Execer, slug string, skills ...string) {
	t.Helper()
	if skills == nil {
		skills = []string{}
	}
	var by int64
	if err := db.QueryRow(ctx, `SELECT ev.created_by FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE p.slug=$1`, slug).Scan(&by); err != nil {
		t.Fatalf("the environment of %s: %v", slug, err)
	}
	if v, err := store.ProjectEnvChange(ctx, db, slug, "", by, store.EnvChange{Skills: skills, Note: "skills (test)"}); err != nil || v == 0 {
		t.Fatalf("the skills of %s: %v", slug, err)
	}
}

// Slots sets the slot answers of the current version of the project's environment (env_versions.slots) to the jsonb SQL expression expr (with args as $1..; the current
// answers are the column slots, so "slots || jsonb_build_object(...)" adds one), in place as EnvServers does, and writes the project's mirror (store.MakeEnvCurrent).
func Slots(t testing.TB, ctx context.Context, db store.Execer, slug, expr string, args ...any) {
	t.Helper()
	var env, ver int64
	err := db.QueryRow(ctx, fmt.Sprintf(`UPDATE ao.env_versions ev SET slots=(%s) FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE ev.id=e.current_version_id AND p.slug=$%d RETURNING e.id, ev.id`, expr, len(args)+1),
		append(args, slug)...).Scan(&env, &ver)
	if err == nil {
		err = store.MakeEnvCurrent(ctx, db, env, ver)
	}
	if err != nil {
		t.Fatalf("the slots of %s (%s): %v", slug, expr, err)
	}
}

// RecordPlan writes the plan of the run of that key on its row as the grant does when it opens (pkg/broker RecordGrant: store.PlanInputs of the run, environment.Compose), for
// a test that renders a run without opening its grant.
func RecordPlan(t testing.TB, ctx context.Context, db PlanDB, runKey string) {
	t.Helper()
	if err := WritePlan(ctx, db, runKey); err != nil {
		t.Fatal(err)
	}
}

// PlanDB is what WritePlan needs: a pool or a transaction.
type PlanDB interface {
	store.Execer
	store.Querier
}

// WritePlan is RecordPlan for a test double that has no testing.TB (a fake launcher's Prepare): the error is returned.
func WritePlan(ctx context.Context, db PlanDB, runKey string) error {
	var run int64
	err := db.QueryRow(ctx, `SELECT id FROM ao.runs WHERE run_key=$1`, runKey).Scan(&run)
	var in environment.Inputs
	if err == nil {
		in, err = store.PlanInputs(ctx, db, store.RunPlanKey(run))
	}
	if err == nil {
		_, err = db.Exec(ctx, `UPDATE ao.runs SET plan=$2 WHERE id=$1`, run, environment.Record(environment.Compose(in)))
	}
	if err != nil {
		return fmt.Errorf("the plan of run %s: %w", runKey, err)
	}
	return nil
}

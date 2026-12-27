package provision_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// purger records the purge steps asked of the broker; failAt makes that step fail.
type purger struct {
	asked  []string
	failAt string
}

func (p *purger) PurgeStep(_ context.Context, slug, step string) (string, error) {
	p.asked = append(p.asked, step)
	if step == p.failAt {
		return "", errors.New("the vault does not answer")
	}
	if step == "repo" {
		return "paranoia/" + slug, nil
	}
	return step + " of " + slug + " removed", nil
}

func seeded(t *testing.T) (context.Context, *pgxpool.Pool, int64) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var owner int64
	if err := pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	return ctx, pool, owner
}

// The guard of migration 0722: every key to a project is ON DELETE CASCADE, and every key to a row a project owns (card, run, chat, env, workflow, decision, image version)
// cascades or is set null, so a delete of the project row removes all that it owns; a new table that forgets this is red here, not a refused delete on the box. The history
// journal holds no key to them: it keeps its rows. Named exceptions say why they may stay NO ACTION.
func TestEveryKeyToAProjectsRowsLetsItsDeleteThrough(t *testing.T) {
	ctx, pool, _ := seeded(t)
	rows, err := pool.Query(ctx, `SELECT conrelid::regclass::text, conname, confrelid::regclass::text, confdeltype::text FROM pg_constraint
		WHERE contype='f' AND connamespace='ao'::regnamespace AND confrelid::regclass::text IN ('ao.projects','ao.cards','ao.runs','ao.chats','ao.envs','ao.workflows','ao.decisions','ao.project_image_versions',
			'ao.env_versions','ao.workflow_versions','ao.instruction_versions','ao.goals_versions','ao.agent_sessions','ao.tool_calls','ao.effects','ao.messages')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var tbl, name, to, del string
		rows.Scan(&tbl, &name, &to, &del)
		n++
		switch {
		case tbl == "ao.projects", // the project row itself, deleted by the same statement
			name == "workflow_bound_0704_workflow_id_fkey",                                      // a row of the project's own, cascaded from it
			name == "agent_versions_default_env_id_fkey",                                        // an agent's default env is a template env; a project env named there refuses the delete, in words
			name == "envs_current_version_id_fkey", name == "workflows_current_version_id_fkey", // a row's own current version, deleted with it
			name == "workflow_versions_template_version_id_fkey", strings.HasPrefix(name, "workflow_copy_0704_"), // a copy points at its template, which is no project's
			name == "runs_common_version_id_fkey",               // the common instructions are no project's
			name == "mcp_servers_project_id_fkey" && del == "n": // a project's own tool server goes by ownServersGo; one another project still uses becomes everyone's (0727)
		case tbl == "ao.history":
			t.Errorf("%s: the history journal holds a key to %s; it must keep its rows when the project goes", name, to)
		case to == "ao.projects" && del != "c":
			t.Errorf("%s (%s -> %s) is ON DELETE %q: a key to a project must cascade (migration 0722)", name, tbl, to, del)
		case del != "c" && del != "n":
			t.Errorf("%s (%s -> %s) is ON DELETE %q: a key to a project's row must cascade or set null (migrations 0722, 0723)", name, tbl, to, del)
		}
	}
	if n < 20 {
		t.Fatalf("only %d keys found: the query no longer sees them", n)
	}
}

// Archive stops a project and keeps it; Unarchive brings it back; neither touches the system project; a live run refuses the archive.
func TestArchiveKeepsEverythingAndUnarchiveBringsItBack(t *testing.T) {
	ctx, pool, by := seeded(t)
	var cards int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.slug='demo'`).Scan(&cards)
	if err := provision.Archive(ctx, pool, "demo", by); err != nil {
		t.Fatal(err)
	}
	var listed, archived bool
	var after int
	pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.projects p WHERE p.slug='demo' AND `+store.ListedProjectSQL+`), EXISTS (SELECT 1 FROM ao.projects WHERE slug='demo' AND archived_at IS NOT NULL),
		(SELECT count(*) FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.slug='demo')`).Scan(&listed, &archived, &after)
	if listed || !archived || after != cards {
		t.Fatalf("archived: listed %v, archived %v, cards %d of %d", listed, archived, after, cards)
	}
	if err := provision.Unarchive(ctx, pool, "demo", by); err != nil {
		t.Fatal(err)
	}
	pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.projects p WHERE p.slug='demo' AND `+store.ListedProjectSQL+`)`).Scan(&listed)
	if !listed {
		t.Fatal("unarchived, the project is still out of the lists")
	}
	var sys string
	pool.QueryRow(ctx, `SELECT slug FROM ao.projects WHERE kind='system'`).Scan(&sys)
	if err := provision.Archive(ctx, pool, sys, by); err == nil || !strings.Contains(err.Error(), "system project") {
		t.Fatalf("the system project: %v", err)
	}
	if _, _, err := dbtest.InsertRun(ctx, pool, "live-1", "rw", "", 900); err != nil {
		t.Fatal(err)
	}
	if err := provision.Archive(ctx, pool, "demo", by); err == nil || !strings.Contains(err.Error(), "live") {
		t.Fatalf("a live run: %v", err)
	}
}

// Delete: refused without the typed name, for the system project and while a run is live; a broker that fails leaves the project archived with every row; then the delete removes
// every row the project owns (each key to it, read from the catalog), keeps the history and adds a line that says what went.
func TestDeleteRemovesEveryRowOfTheProjectAndKeepsTheHistory(t *testing.T) {
	ctx, pool, by := seeded(t)
	p := &purger{}
	var id int64
	pool.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug='demo'`).Scan(&id)
	run, card, err := dbtest.InsertRun(ctx, pool, "del-1", "rw", "", 901)
	if err != nil {
		t.Fatal(err)
	}
	// rows the immutability triggers and the history journal guard
	for _, q := range []string{
		`INSERT INTO ao.history(actor_id, kind, action, project_id, card_id, run_id, summary) VALUES ($1,'card','card.moved',$2,$3,$4,'before the delete')`,
		`INSERT INTO ao.deputy_checks(card_id, placement, attempt, started_by, run_id, verdict) SELECT $3, 1, 1, $1, $4, 'pass' WHERE $2::bigint > 0`,
	} {
		if _, err := pool.Exec(ctx, q, by, id, card, run); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	pool.Exec(ctx, `UPDATE ao.projects SET goals='the goals of demo' WHERE id=$1`, id)

	if _, err := provision.Delete(ctx, pool, p, nil, "demo", "dmeo", by); err == nil || !strings.Contains(err.Error(), "Type the project's name") {
		t.Fatalf("a wrong name: %v", err)
	}
	if _, err := provision.Delete(ctx, pool, p, nil, "demo", "demo", by); err == nil || !strings.Contains(err.Error(), "live") {
		t.Fatalf("a live run: %v", err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET status='ok', ended_at=now() WHERE id=$1`, run)
	var sys string
	pool.QueryRow(ctx, `SELECT slug FROM ao.projects WHERE kind='system'`).Scan(&sys)
	if _, err := provision.Delete(ctx, pool, p, nil, sys, sys, by); err == nil || !strings.Contains(err.Error(), "system project") {
		t.Fatalf("the system project: %v", err)
	}
	p.failAt = "memory"
	if _, err := provision.Delete(ctx, pool, p, nil, "demo", "demo", by); err == nil || !strings.Contains(err.Error(), "stopped at its memory step") {
		t.Fatalf("a failing broker: %v", err)
	}
	var archived bool
	var steps string
	pool.QueryRow(ctx, `SELECT archived_at IS NOT NULL, (SELECT string_agg(step||'='||status, ',' ORDER BY step) FROM ao.project_provision WHERE project_id=$1 AND step LIKE 'purge_%')
		FROM ao.projects WHERE id=$1`, id).Scan(&archived, &steps)
	if !archived || steps != "purge_memory=failed,purge_repo=ok" {
		t.Fatalf("after a failed step the project must stay, archived, with each step recorded: archived %v, %q", archived, steps)
	}
	if err := provision.Unarchive(ctx, pool, "demo", by); err == nil || !strings.Contains(err.Error(), "Delete it again") {
		t.Fatalf("a project half deleted came back: %v", err)
	}
	p.failAt, p.asked = "", nil
	got, err := provision.Delete(ctx, pool, p, nil, "demo", "demo", by)
	if err != nil {
		t.Fatal(err)
	}
	if got.Repo != "paranoia/demo" || strings.Join(p.asked, ",") != "memory,vault" {
		t.Fatalf("the retry must skip the done step: %+v, asked %v", got, p.asked)
	}
	keys, err := pool.Query(ctx, `SELECT conrelid::regclass::text, a.attname FROM pg_constraint c JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=c.conkey[1]
		WHERE contype='f' AND connamespace='ao'::regnamespace AND confrelid='ao.projects'::regclass AND array_length(conkey,1)=1`)
	if err != nil {
		t.Fatal(err)
	}
	var cols [][2]string
	for keys.Next() {
		var tbl, col string
		keys.Scan(&tbl, &col)
		cols = append(cols, [2]string{tbl, col})
	}
	keys.Close()
	for _, c := range append(cols, [2]string{"ao.projects", "id"}, [2]string{"ao.cards", "id"}) {
		var left int
		v := id
		if c[0] == "ao.cards" && c[1] == "id" {
			v = card
		}
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+c[0]+` WHERE `+c[1]+`=$1`, v).Scan(&left); err != nil || left != 0 {
			t.Errorf("%s.%s: %d rows of the deleted project are left (%v)", c[0], c[1], left, err)
		}
	}
	var refs int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.secret_refs WHERE bao_path LIKE 'projects/demo/%' OR name LIKE 'memory/ao-p-demo/%'`).Scan(&refs)
	if refs != 0 {
		t.Errorf("%d secret declarations of demo are left", refs)
	}
	var kept, line int
	var summary string
	pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE summary='before the delete'), count(*) FILTER (WHERE action='project.deleted'), max(summary) FILTER (WHERE action='project.deleted')
		FROM ao.history WHERE project_id=$1`, id).Scan(&kept, &line, &summary)
	if kept != 1 || line != 1 || !strings.Contains(summary, "paranoia/demo") {
		t.Fatalf("history: kept %d, deleted lines %d, %q", kept, line, summary)
	}
	// Every deploy runs the product seed again: it must not bring the deleted project back (demo is a fixture, not part of the product seed).
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var back int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.projects WHERE slug='demo'`).Scan(&back)
	if back != 0 {
		t.Errorf("the product seed re-created the deleted project demo")
	}
}

// A server whose every secret is the project's and that nothing else uses goes with the project (Task 3: each test project's own site server refused its delete, and the
// project's slot refused the server's remove); one another project uses still refuses the delete.
func TestDeleteTakesTheProjectsOwnServersAndRefusesASharedOne(t *testing.T) {
	ctx, pool, by := seeded(t)
	srv := func(name, slug string) int64 {
		var ref, id int64
		if err := pool.QueryRow(ctx, `INSERT INTO ao.secret_refs(name, bao_path) VALUES ($1, $1) RETURNING id`, "projects/"+slug+"/"+name).Scan(&ref); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO ao.mcp_servers(name, transport, url, ro_strategy, rw_secret_ref_id) VALUES ($1, 'http', 'http://127.0.0.1:9/mcp', 'gateway_allowlist', $2) RETURNING id`, name, ref).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	slot := func(slug string, id int64) {
		dbtest.Slots(t, ctx, pool, slug, `slots || jsonb_build_object('site', $1::bigint)`, id)
	}
	own, shared := srv("demo_site", "demo"), srv("demo_shared", "demo")
	removed := srv("demo_gone", "demo") // a server removed on the Integrations page is a tombstone that still names its secret; it goes with the project's secrets
	if _, err := pool.Exec(ctx, `UPDATE ao.mcp_servers SET removed_at=now() WHERE id=$1`, removed); err != nil {
		t.Fatal(err)
	}
	slot("demo", own)
	slot("second", shared)
	if _, err := provision.Delete(ctx, pool, &purger{}, nil, "demo", "demo", by); err == nil || !strings.Contains(err.Error(), "demo_shared") {
		t.Fatalf("a server another project uses: %v", err)
	}
	slot("second", 0)
	if _, err := provision.Delete(ctx, pool, &purger{}, nil, "demo", "demo", by); err != nil {
		t.Fatal(err)
	}
	var left int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.mcp_servers WHERE id IN ($1,$2,$3)`, own, shared, removed).Scan(&left)
	if left != 0 {
		t.Fatalf("%d of the project's own servers are left", left)
	}
}

// A server scoped to the project (migration 0727) goes with it even when it holds no secret of the project (a stdio server, or one with no credential); one scoped to it that
// another project's environment lists stays, and becomes every project's.
func TestDeleteTakesTheServersScopedToTheProject(t *testing.T) {
	ctx, pool, by := seeded(t)
	srv := func(name string) int64 {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO ao.mcp_servers(name, transport, command, ro_strategy, project_id) VALUES ($1, 'stdio', '{run}', 'gateway_allowlist', (SELECT id FROM ao.projects WHERE slug='demo')) RETURNING id`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	own, lent := srv("demo_browser"), srv("demo_lent")
	if _, err := pool.Exec(ctx, `UPDATE ao.env_versions SET mcp_server_ids = mcp_server_ids || $1::bigint WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=(SELECT id FROM ao.projects WHERE slug='second'))`, lent); err != nil {
		t.Fatal(err)
	}
	if _, err := provision.Delete(ctx, pool, &purger{}, nil, "demo", "demo", by); err != nil {
		t.Fatal(err)
	}
	var ownLeft, lentGlobal int
	pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM ao.mcp_servers WHERE id=$1), (SELECT count(*) FROM ao.mcp_servers WHERE id=$2 AND project_id IS NULL)`, own, lent).Scan(&ownLeft, &lentGlobal)
	if ownLeft != 0 || lentGlobal != 1 {
		t.Fatalf("the project's own server left: %d; the lent one every project's: %d", ownLeft, lentGlobal)
	}
}

// A skill source, a code host and a provider that were removed are tombstones that may still name a credential of the project; the project's delete lets them go of it (they stay,
// for the history) instead of failing on the secret, and the removed ones are no "use" that keeps the project from being deleted.
func TestDeleteLetsTheRemovedObjectsGoOfTheProjectsSecrets(t *testing.T) {
	ctx, pool, by := seeded(t)
	var ref int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.secret_refs(name, bao_path) VALUES ('projects/demo/gone/value', 'projects/demo/gone') RETURNING id`).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO ao.skill_sources(name,kind,url,ref,credential_id,removed_at) VALUES ('gone-src','git','https://x.test/t.git','main',$1,now())`,
		`INSERT INTO ao.code_hosts(name,module,web_url,api_url,host_config,token_ref_id,removed_at) VALUES ('gone-host','forgejo','http://x','http://x','{"url_key":"u","repo_key":"r","token_env":"t"}',$1,now())`,
		`INSERT INTO ao.providers(name,wire,base_url,auth,secret_ref_id,removed_at) VALUES ('gone-prov','openai','https://x.test/v1','bearer',$1,now())`,
	} {
		if _, err := pool.Exec(ctx, q, ref); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := provision.Delete(ctx, pool, &purger{}, nil, "demo", "demo", by); err != nil {
		t.Fatalf("a project whose secret removed objects still name: %v", err)
	}
	var left, kept int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.secret_refs WHERE id=$1`, ref).Scan(&left)
	pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM ao.skill_sources WHERE name='gone-src' AND credential_id IS NULL)+(SELECT count(*) FROM ao.code_hosts WHERE name='gone-host' AND token_ref_id IS NULL)+(SELECT count(*) FROM ao.providers WHERE name='gone-prov' AND secret_ref_id IS NULL)`).Scan(&kept)
	if left != 0 || kept != 3 {
		t.Fatalf("the secret is left %d; the tombstones that kept their rows without it: %d of 3", left, kept)
	}
}

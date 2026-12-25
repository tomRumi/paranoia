package main

import (
	"context"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/egress"
	"agent_orchestrator/pkg/imagebuild"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"github.com/jackc/pgx/v5/pgxpool"
)

// seeded opens a seeded database and returns a pool with a live run of mode `mode` (run key "k-"+mode).
func seeded(t *testing.T, mode string, no int) (context.Context, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hd := t.TempDir()
	os.WriteFile(hd+"/run", []byte("#!/bin/sh\n"), 0o755)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: hd, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dbtest.InsertRun(ctx, pool, "k-"+mode, mode, "", no); err != nil {
		t.Fatal(err)
	}
	return ctx, pool
}

// The egress list of a run is the env's hosts whose allowed_in covers the run's mode (design 6.3): the column is written allowed_in in the env version's JSON, so the reader must
// read that name. (A field without its tag read "allowedin", found nothing, and gave every run the hosts of both modes.)
func TestHostsOfFollowsAllowedIn(t *testing.T) {
	for mode, want := range map[string][]string{"ro": {"ro-only.test", "both.test"}, "rw": {"rw-only.test", "both.test"}} {
		ctx, pool := seeded(t, mode, 990)
		pool.Exec(ctx, `UPDATE ao.env_versions SET egress='[{"host":"rw-only.test","allowed_in":"rw"},{"host":"ro-only.test","allowed_in":"ro"},{"host":"both.test","allowed_in":"both"}]'`)
		got, err := hostsOf(ctx, pool, contract.WakeSpec{RunKey: "k-" + mode, Mode: mode})
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("a %s run's egress list = %v (%v), want %v", mode, got, err, want)
		}
	}
}

// Production LIVE (design M3 §4.5, Q1; every production run is provider anthropic-max, model claude-opus-5-5, harness claude): its provider row as migrations 0726 and 0728 leave
// it (module claude, base URL https://api.anthropic.com, egress_hosts NULL) on an env that lists api.anthropic.com gives the run exactly the env's list, in its order, nothing
// added. On an env that lists nothing (a fresh install) the run now reaches its own provider's host. A never list that names that host makes the wall refuse the list
// (launcher.CheckHosts, what Prepare runs): the Model providers page refuses such a provider at Add, and readiness names it before any Prepare (pkg/ready providerHost).
func TestHostsOfAddsTheRunsOwnProviderHost(t *testing.T) {
	ctx, pool := seeded(t, "rw", 992)
	for _, q := range []string{
		`INSERT INTO ao.providers(name,wire,base_url,auth,module) VALUES ('anthropic-max','anthropic','https://api.anthropic.com','anthropic_oauth','claude')`,
		`INSERT INTO ao.provider_models(provider_id,model,vision) SELECT id,'claude-opus-5-5',true FROM ao.providers WHERE name='anthropic-max'`,
		`UPDATE ao.runs SET provider_id=(SELECT id FROM ao.providers WHERE name='anthropic-max'), model='claude-opus-5-5' WHERE run_key='k-rw'`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	sp := contract.WakeSpec{RunKey: "k-rw", Mode: "rw"}
	list := func(egress string) []string {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE ao.env_versions SET egress=$1::jsonb WHERE id=(SELECT env_version_id FROM ao.runs WHERE run_key='k-rw')`, egress); err != nil {
			t.Fatal(err)
		}
		got, err := hostsOf(ctx, pool, sp)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	prod := `[{"host":"registry.npmjs.org","allowed_in":"both"},{"host":"api.anthropic.com","allowed_in":"both"},{"host":"github.com","allowed_in":"rw"}]`
	if got, want := list(prod), []string{"registry.npmjs.org", "api.anthropic.com", "github.com"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("production's run: %v, want the env's own list %v unchanged", got, want)
	}
	if got := list(`[]`); !reflect.DeepEqual(got, []string{"api.anthropic.com"}) {
		t.Fatalf("an env that lists nothing: %v, want the provider's host", got)
	}
	pool.Exec(ctx, `UPDATE ao.providers SET egress_hosts='{api.anthropic.com,statsig.anthropic.com}' WHERE name='anthropic-max'`) // recorded by the page from the module
	if got := list(prod); !reflect.DeepEqual(got, []string{"registry.npmjs.org", "api.anthropic.com", "github.com", "statsig.anthropic.com"}) {
		t.Fatalf("recorded module hosts: %v", got)
	}
	if err := launcher.CheckHosts(list(`[]`), []string{".anthropic.com"}); err == nil || !strings.Contains(err.Error(), "anthropic.com") {
		t.Fatalf("a never-listed provider host passed the wall's check: %v", err)
	}
}

// A missing never list stops the start with words; it is not read as "nothing is forbidden".
func TestNeverHostsMissingRowStopsAStart(t *testing.T) {
	ctx, pool := seeded(t, "ro", 991)
	if got, err := neverHosts(ctx, pool); err != nil || len(got) != 0 {
		t.Fatalf("the seeded list = %v, %v; want an empty list and no error", got, err)
	}
	pool.Exec(ctx, `DELETE FROM ao.settings WHERE key='egress_never_hosts'`)
	if got, err := neverHosts(ctx, pool); err == nil {
		t.Fatalf("without the setting the never list read as %v with no error: the wall would open", got)
	}
}

// The changed files a tester's pass on a project of the kind files rests on are recorded by the product when a run is prepared, once per run, as evidence of the kind branch_diff by the
// system actor. A project with no repository says so in words (no diff to invent).
func TestThePreparedRunHasTheProductsRecordOfTheChange(t *testing.T) {
	ctx, pool := seeded(t, "ro", 901)
	sp := contract.WakeSpec{RunKey: "k-ro", Project: "demo", CardKey: "DEMO-901"}
	for i := 0; i < 2; i++ { // Prepare is asked again for every launch tick
		if err := recordChange(ctx, pool, nil, nil, sp); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var body, by string
	if err := pool.QueryRow(ctx, `SELECT count(*), max(e.body), max(a.name) FROM ao.evidence e JOIN ao.runs r ON r.id=e.run_id JOIN ao.actors a ON a.id=e.created_by WHERE r.run_key='k-ro' AND e.kind='branch_diff'`).Scan(&n, &body, &by); err != nil {
		t.Fatal(err)
	}
	if n != 1 || by != "system" || !strings.Contains(body, "keeps no repository") {
		t.Fatalf("want one row by the system saying the project keeps no repository, got %d by %q: %q", n, by, body)
	}
}

// The run's network is recorded once per network, from when, and when it was removed (pkg/egress attributes the proxy's lines by octet and that window).
func TestTheRunRowRecordsItsNetworkWindow(t *testing.T) {
	ctx, pool := seeded(t, "ro", 992)
	rec, gone := recordNetwork(pool), networkGone(pool)
	sp := contract.WakeSpec{RunKey: "k-ro"}
	if err := rec(ctx, sp, 7, "aonet-k-ro"); err != nil {
		t.Fatal(err)
	}
	var from1 time.Time
	pool.QueryRow(ctx, `SELECT n.net_from FROM ao.run_networks n JOIN ao.runs r ON r.id=n.run_id WHERE r.run_key='k-ro'`).Scan(&from1)
	time.Sleep(20 * time.Millisecond)
	if err := rec(ctx, sp, 7, "aonet-k-ro"); err != nil { // Prepare repeats
		t.Fatal(err)
	}
	gone(ctx, "k-ro") // dbtest names the container after the run key
	var n, oct int
	var net string
	var from2 time.Time
	var to *time.Time
	if err := pool.QueryRow(ctx, `SELECT count(*) OVER (), n.octet, n.network, n.net_from, n.net_to FROM ao.run_networks n JOIN ao.runs r ON r.id=n.run_id WHERE r.run_key='k-ro'`).Scan(&n, &oct, &net, &from2, &to); err != nil {
		t.Fatal(err)
	}
	if n != 1 || oct != 7 || net != "aonet-k-ro" || !from2.Equal(from1) || to == nil || to.Before(from2) {
		t.Fatalf("%d rows: octet %d net %q from %v (first %v) to %v", n, oct, net, from2, from1, to)
	}
}

// A second Prepare of the run on another octet (its network was removed and made again) adds a window and leaves the first one whole: the proxy's lines of the first network still
// belong to the run.
func TestARePrepareKeepsTheFirstWindow(t *testing.T) {
	ctx, pool := seeded(t, "ro", 993)
	rec, gone := recordNetwork(pool), networkGone(pool)
	sp := contract.WakeSpec{RunKey: "k-ro"}
	at := time.Now().Truncate(time.Second)
	if err := rec(ctx, sp, 7, "aonet-k-ro"); err != nil {
		t.Fatal(err)
	}
	gone(ctx, "k-ro")
	if err := rec(ctx, sp, 8, "aonet-k-ro"); err != nil {
		t.Fatal(err)
	}
	var run int64
	pool.QueryRow(ctx, `SELECT id FROM ao.runs WHERE run_key='k-ro'`).Scan(&run)
	line := at.UTC().Format(time.RFC3339Nano) + " " + strconv.FormatInt(at.Unix(), 10) + " 10.90.7.4 CONNECT first.test:443 TCP_TUNNEL/200"
	if _, err := egress.Ingest(ctx, pool, "sq", "10.90", line); err != nil {
		t.Fatal(err)
	}
	var n int
	pool.QueryRow(ctx, `SELECT coalesce(sum(requests),0) FROM ao.egress_hosts WHERE run_id=$1 AND host='first.test'`, run).Scan(&n)
	if n != 1 {
		t.Fatalf("a line of the run's first network belongs to run %d's records %d times, want once", run, n)
	}
}

// A build's network is recorded like a run's (by its unit), and the proxy's lines of it are the build's: a refused host is the build's refusal, an allowed one is not, and neither is a
// stray or a run's line (fn-image-guards (b): the build page reads this).
func TestAnImageBuildsRefusedHostIsItsOwn(t *testing.T) {
	ctx, pool := seeded(t, "ro", 994)
	var proj, ver, actor, build int64
	pool.QueryRow(ctx, `SELECT id FROM ao.projects ORDER BY id LIMIT 1`).Scan(&proj)
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&actor)
	pool.QueryRow(ctx, `INSERT INTO ao.project_image_versions(project_id,version,containerfile,bases,sha,created_by) VALUES ($1,1,'FROM x','{}','s',$2) RETURNING id`, proj, actor).Scan(&ver)
	if err := pool.QueryRow(ctx, `INSERT INTO ao.project_image_builds(project_id,version_id,image_ref,unit,minutes,memory,cpus,pids,created_by) VALUES ($1,$2,'localhost/x:1','ao-imgbuild-t-1',1,'1g',1,64,$3) RETURNING id`,
		proj, ver, actor).Scan(&build); err != nil {
		t.Fatal(err)
	}
	rec, gone := recordNetwork(pool), networkGone(pool)
	if err := rec(ctx, contract.WakeSpec{RunKey: "ao-imgbuild-t-1"}, 9, "aonet-ao-imgbuild-t-1"); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Truncate(time.Second).UTC()
	stamp := at.Format(time.RFC3339Nano) + " " + strconv.FormatInt(at.Unix(), 10)
	text := stamp + " 10.90.9.4 CONNECT denied.test:443 TCP_DENIED/403\n" + stamp + " 10.90.9.4 CONNECT denied.test:443 TCP_DENIED/403\n" + stamp + " 10.90.9.4 CONNECT ok.test:443 TCP_TUNNEL/200\n" +
		stamp + " 10.90.99.4 CONNECT stray.test:443 TCP_DENIED/403"
	if _, err := egress.Ingest(ctx, pool, "sq", "10.90", text); err != nil {
		t.Fatal(err)
	}
	got, err := imagebuild.Refusals(ctx, pool, build)
	if err != nil || !reflect.DeepEqual(got, []imagebuild.Refusal{{Host: "denied.test", N: 2}}) {
		t.Fatalf("refusals of the build: %v %v", got, err)
	}
	var stray int
	pool.QueryRow(ctx, `SELECT coalesce(sum(requests),0) FROM ao.egress_hosts WHERE run_id=0 AND build_id=0 AND host='stray.test'`).Scan(&stray)
	if stray != 1 {
		t.Fatalf("the stray line is %d times unattributed, want once", stray)
	}
	gone(ctx, "ao-imgbuild-t-1")
	var open int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.run_networks WHERE build_id=$1 AND net_to IS NULL`, build).Scan(&open)
	if open != 0 {
		t.Fatal("the build's window is still open after its network went")
	}
}

// Open egress (slice 10): the agent version's own switch open_web, and one of two ways to be let out. An attended run (a chat turn a person typed) is, as before. A run that can change nothing
// (ro, and its agent set to no tool servers: the researcher, started by the deputy-owner and typed by nobody) is too: it does not depend on attended. And the grant must put no secret into
// the container, except the subscription token for an agent whose owner accepted the exposure; a tool credential file is never accepted. The decision is recorded on the run row
// (open_egress), the column the holds key on; a run that holds a secret keeps its normal list, and a chat's thread says why once.
func TestOpenEgressFollowsTheAgentsSwitchesAndTheGrant(t *testing.T) {
	ctx, pool := seeded(t, "rw", 993)
	sp := contract.WakeSpec{RunKey: "k-rw", Mode: "rw"}
	var chatID int64
	pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, id FROM ao.agents WHERE name='deputy-owner' RETURNING id`).Scan(&chatID)
	x := func(q string, a ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, a...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	want := func(label string, open bool) {
		t.Helper()
		x(`UPDATE ao.runs SET open_egress=false WHERE run_key='k-rw'`)
		got, err := openEgress(ctx, pool, sp)
		var col bool
		pool.QueryRow(ctx, `SELECT open_egress FROM ao.runs WHERE run_key='k-rw'`).Scan(&col)
		if err != nil || got != open || col != open {
			t.Fatalf("%s: open=%v column=%v (%v), want %v", label, got, col, err, open)
		}
	}
	version := func(web, exposure, noTools bool) { // the switches of the version the run was started with
		x(`UPDATE ao.agent_versions SET open_web=$1, accept_token_exposure=$2, no_tool_servers=$3 WHERE id=(SELECT agent_version_id FROM ao.runs WHERE run_key='k-rw')`, web, exposure, noTools)
	}
	mode := func(m string) { x(`UPDATE ao.runs SET mode=$1 WHERE run_key='k-rw'`, m); sp.Mode = m }
	const clean = `{"provider":{"name":"p"}}`
	const token = `{"provider":{"name":"p","key":{"name":"k","mount":"m","path":"p","field":"f"},"env_name":"CLAUDE_CODE_OAUTH_TOKEN"}}`
	const file = `{"provider":{"name":"p"},"files":[{"file":"t","ref":{"name":"k","mount":"m","path":"p","field":"f"}}]}`
	grant := func(g string) { x(`UPDATE ao.runs SET grant_json=NULLIF($1,'')::jsonb WHERE run_key='k-rw'`, g) }

	grant(clean)
	want("an unattended run of an agent with no switch on", false)
	x(`UPDATE ao.runs SET attended=true, chat_id=$1 WHERE run_key='k-rw'`, chatID)
	want("an attended run of an agent whose open web is off, no secret", false)
	version(true, false, false)
	grant("")
	want("open web on, attended, no stored grant yet", false)
	grant(token)
	want("open web on, attended, the token in the container, exposure not accepted", false)
	want("the same again", false)
	var lines int
	var body string
	pool.QueryRow(ctx, `SELECT count(*), coalesce(max(body),'') FROM ao.messages WHERE chat_id=$1 AND role='system'`, chatID).Scan(&lines, &body)
	if lines != 1 || body != openOffWords {
		t.Errorf("the thread has %d notice(s), %q: want the one line, once", lines, body)
	}
	grant(clean)
	want("open web on, attended, no secret", true)

	x(`UPDATE ao.runs SET attended=false, chat_id=NULL WHERE run_key='k-rw'`)
	want("open web on, unattended, tool servers as the environment lists, rw: a scheduled run stays walled", false)
	mode("ro")
	want("open web on, unattended, ro, but tool servers on: it could still call one", false)
	version(true, false, true)
	want("the researcher: open web, no tool servers, ro, unattended, no secret", true)
	mode("rw")
	want("the same agent in an rw run: its /work could be written", false)
	mode("ro")

	grant(token)
	want("the researcher with the token in its container, exposure not accepted", false)
	version(true, true, true)
	want("the same, the owner accepted the exposure", true)
	version(false, true, true)
	want("exposure accepted but open web off", false)
	version(true, true, true)
	grant(file)
	want("exposure accepted, but a tool credential is a file in the container", false)
	grant(clean)
	want("exposure accepted, no secret at all", true)

	// The 9A rule (Fable on #131): the token is accepted only in a run that can change nothing. An attended run of an agent with tool servers (the deputy-owner, typed by the owner) that
	// holds the token stays walled, whatever its switches say; so does an rw run of an agent with none.
	x(`UPDATE ao.runs SET attended=true, chat_id=$1 WHERE run_key='k-rw'`, chatID)
	grant(token)
	version(true, true, false)
	mode("rw")
	want("attended, tool servers on, rw, the token in the container, exposure accepted", false)
	mode("ro")
	want("attended, tool servers on, ro, the token in the container, exposure accepted", false)
	version(true, true, true)
	mode("rw")
	want("attended, no tool servers, but rw, the token, exposure accepted", false)
	mode("ro")
	want("attended, no tool servers, ro, the token, exposure accepted", true)
}

// PAR-110: a typed turn of a session about a project gets no open web; where it would have been let out, and only there, its writes are held (runs.writes_held).
func TestOpenEgressHoldsTheWritesOfASessionAboutAProject(t *testing.T) {
	ctx, pool := seeded(t, "rw", 994)
	var chatID int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by, project_id) SELECT a.id, a.id, p.id FROM ao.agents a, ao.projects p
		WHERE a.name='deputy-owner' AND p.kind<>'system' ORDER BY p.id LIMIT 1 RETURNING id`).Scan(&chatID); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		label, grant string
		web, held    bool
	}{
		{"open web on, no secret", `{"provider":{"name":"p"}}`, true, true},
		{"open web off", `{"provider":{"name":"p"}}`, false, false},
		{"a tool credential is a file in the container", `{"provider":{"name":"p"},"files":[{"file":"t","ref":{"name":"k","mount":"m","path":"p","field":"f"}}]}`, true, false},
		{"no stored grant", "", true, false},
	} {
		if _, err := pool.Exec(ctx, `UPDATE ao.agent_versions SET open_web=$1 WHERE id=(SELECT agent_version_id FROM ao.runs WHERE run_key='k-rw')`, c.web); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE ao.runs SET attended=true, chat_id=$1, writes_held=false, open_egress=false, grant_json=NULLIF($2,'')::jsonb WHERE run_key='k-rw'`, chatID, c.grant); err != nil {
			t.Fatal(err)
		}
		open, err := openEgress(ctx, pool, contract.WakeSpec{RunKey: "k-rw", Mode: "rw"})
		var held, col bool
		pool.QueryRow(ctx, `SELECT writes_held, open_egress FROM ao.runs WHERE run_key='k-rw'`).Scan(&held, &col)
		if err != nil || open || col || held != c.held {
			t.Errorf("%s: open=%v open_egress=%v writes_held=%v (%v), want not open and held=%v", c.label, open, col, held, err, c.held)
		}
	}
}

// 9C: a run whose model key the broker holds reaches its provider only through the broker, so the provider's host is not on its egress list; a run that holds its own token keeps it.
func TestHostsOfLeavesOutTheProviderHostOfAProxiedKey(t *testing.T) {
	ctx, pool := seeded(t, "rw", 993)
	for _, q := range []string{
		`INSERT INTO ao.providers(name,wire,base_url,auth) VALUES ('api-key-prov','anthropic','https://api.anthropic.com','anthropic_key')`,
		`INSERT INTO ao.provider_models(provider_id,model) SELECT id,'m' FROM ao.providers WHERE name='api-key-prov'`,
		`UPDATE ao.runs SET provider_id=(SELECT id FROM ao.providers WHERE name='api-key-prov'), model='m' WHERE run_key='k-rw'`,
		`UPDATE ao.env_versions SET egress='[{"host":"github.com","allowed_in":"rw"}]'`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	sp := contract.WakeSpec{RunKey: "k-rw", Mode: "rw"}
	list := func(grant string) []string {
		t.Helper()
		pool.Exec(ctx, `UPDATE ao.runs SET grant_json=$1::jsonb WHERE run_key='k-rw'`, grant)
		got, err := hostsOf(ctx, pool, sp)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := list(`{"provider":{"proxied":true}}`); !reflect.DeepEqual(got, []string{"github.com"}) {
		t.Errorf("a proxied key: %v, want the env's list only", got)
	}
	if got := list(`{"provider":{}}`); !reflect.DeepEqual(got, []string{"github.com", "api.anthropic.com"}) {
		t.Errorf("a run that holds its own key: %v, want the provider's host too", got)
	}
}

// PAR-170: the architect's run is walled before and after a research. Its proxy rules are what hostsOf and openEgress make of the run, so both are asked before the question, and after a
// clean and a suspect answer has been handed to it.
func TestResearchLeavesTheArchitectsProxyRulesAsTheyWere(t *testing.T) {
	ctx, pool := seeded(t, "ro", 994)
	x := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	x(`UPDATE ao.runs r SET agent_id=a.id, agent_version_id=a.current_version_id, grant_json='{"provider":{"name":"p"}}' FROM ao.agents a WHERE a.name='architect' AND r.run_key='k-ro'`)
	x(`UPDATE ao.env_versions SET egress='[{"host":"github.com","allowed_in":"both"}]'`)
	sp := contract.WakeSpec{RunKey: "k-ro", Mode: "ro"}
	rules := func(when string) []string {
		t.Helper()
		hosts, err := hostsOf(ctx, pool, sp)
		if err != nil {
			t.Fatal(err)
		}
		open, err := openEgress(ctx, pool, sp)
		var recorded bool
		pool.QueryRow(ctx, `SELECT open_egress FROM ao.runs WHERE run_key='k-ro'`).Scan(&recorded)
		if err != nil || open || recorded {
			t.Fatalf("%s: open egress %v, recorded %v (%v)", when, open, recorded, err)
		}
		return hosts
	}
	before := rules("before")
	if len(before) == 0 {
		t.Fatal("the run has no rules to compare")
	}
	for name, set := range map[string]string{"clean": `screen_outcome='scored', screen_score=0.01`, "suspect": `screen_outcome='flagged', screen_score=0.97`} {
		x(`INSERT INTO ao.card_research(card_id, run_id, question) SELECT card_id, id, 'Is it true?' FROM ao.runs WHERE run_key='k-ro'`)
		x(`UPDATE ao.card_research SET state='answered', answer='See https://example.org', closed_at=now(), given_run_id=run_id, ` + set + ` WHERE state='asked'`)
		if name == "suspect" {
			x(`UPDATE ao.runs SET research_suspect=true WHERE run_key='k-ro'`)
		}
		if after := rules("after a " + name + " answer"); !reflect.DeepEqual(after, before) {
			t.Errorf("after a %s answer the rules are %v, before %v", name, after, before)
		}
	}
}

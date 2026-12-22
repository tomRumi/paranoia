package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// PlanInputs has two keys over one read (design v3 M4 §3.2): a run started now for a node reads exactly what the page's would-be run of that node reads, and a version saved after
// the start changes the would-be run only; the run keeps the versions pinned on its row.
func TestPlanInputsOfARunAndOfTheRunThatWouldStartNowAreOneRead(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy) VALUES ('plan_site','http','http://127.0.0.1:8324/mcp','gateway_allowlist'), ('plan_other','http','http://127.0.0.1:8325/mcp','gateway_allowlist')`)
	x(`INSERT INTO ao.secret_refs(name,bao_path,bao_field) VALUES ('plan-file','agent_orchestrator/plan/file','value')`)
	// the engine's run of n3 (the engineer's step, read-only in the skeleton) on demo's current versions
	run, _, err := dbtest.InsertRun(ctx, pool, "R-plan", "ro", "", 9002)
	if err != nil {
		t.Fatal(err)
	}
	x(`UPDATE ao.runs r SET env_version_id=e.current_version_id, workflow_version_id=w.current_version_id,
		harness_version_id=(SELECT hv.id FROM ao.harness_versions hv JOIN ao.agent_versions av ON av.harness_name=hv.name WHERE av.id=r.agent_version_id AND hv.is_current)
		FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id JOIN ao.workflows w ON w.id=p.workflow_id WHERE p.slug='demo' AND r.id=$1`, run)
	x(`UPDATE ao.env_versions SET mcp_server_ids=ARRAY[(SELECT id FROM ao.mcp_servers WHERE name='plan_site')], tools='["playwright"]', allow_dangerous=true,
		secrets=jsonb_build_array(jsonb_build_object('secret_ref_id',(SELECT id FROM ao.secret_refs WHERE name='plan-file'),'file_name','admin-password','in_ro',true))
		WHERE id=(SELECT env_version_id FROM ao.runs WHERE id=$1)`, run)
	dbtest.Slots(t, ctx, pool, "demo", `jsonb_build_object('target',(SELECT id FROM ao.mcp_servers WHERE name='plan_other'),'unfilled','none')`)

	got, err := store.PlanInputs(ctx, pool, store.RunPlanKey(run))
	if err != nil {
		t.Fatal(err)
	}
	would, err := store.PlanInputs(ctx, pool, store.WouldBePlanKey("demo", "n3"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, would) {
		t.Fatalf("the run and the would-be run of its node read different inputs:\n run %+v\nwould %+v", got, would)
	}
	var site, other int64
	pool.QueryRow(ctx, `SELECT (SELECT id FROM ao.mcp_servers WHERE name='plan_site'), (SELECT id FROM ao.mcp_servers WHERE name='plan_other')`).Scan(&site, &other)
	if got.Project != "demo" || got.Mode != "ro" || got.Node != "n3" || got.CardLess || got.Agent == 0 || len(got.Workflow) == 0 ||
		!reflect.DeepEqual(got.Env.Extra, []int64{site}) || !got.Env.AllowDangerous || !reflect.DeepEqual(got.Env.Carried, []string{"playwright"}) ||
		len(got.Env.Files) != 1 || got.Env.Files[0].File != "admin-password" || !reflect.DeepEqual(got.Env.Slots, map[string]environment.SlotAnswer{"target": {Server: other}, "unfilled": {None: true}}) ||
		got.Servers[site].Name != "plan_site" || got.Servers[site].Kind != environment.KindHTTP || got.Harness == "" || got.Env.Number == 0 || got.Env.Image == "" ||
		got.Names[got.Env.Files[0].Secret] != "plan-file" {
		t.Fatalf("the inputs do not hold the rows: %+v", got)
	}

	// a version saved after the start: the would-be run reads it, the run its own
	x(`WITH v AS (INSERT INTO ao.env_versions(env_id,version,image_ref,created_by,mcp_server_ids) SELECT env_id, version+1000, image_ref, created_by, '{}' FROM ao.env_versions WHERE id=(SELECT env_version_id FROM ao.runs WHERE id=$1) RETURNING id, env_id)
		UPDATE ao.envs SET current_version_id=(SELECT id FROM v) WHERE id=(SELECT env_id FROM v)`, run)
	again, err := store.PlanInputs(ctx, pool, store.RunPlanKey(run))
	if err != nil || !reflect.DeepEqual(again, got) {
		t.Fatalf("the run's inputs moved with the environment: %v %+v", err, again)
	}
	would, err = store.PlanInputs(ctx, pool, store.WouldBePlanKey("demo", "n3"))
	if err != nil || would.Env.Version == got.Env.Version || len(would.Env.Extra) != 0 {
		t.Fatalf("the would-be run does not read the current version: %v %+v", err, would.Env)
	}
	if _, err := store.PlanInputs(ctx, pool, store.WouldBePlanKey("demo", "n99")); err == nil {
		t.Fatal("a node the workflow does not have gives inputs")
	}
}

// A run with no card (a chat, a check) has a key of its own on the one read: the run's row (its pinned versions) and the agent's run that would start now in the system project read
// the same inputs, and Compose gives them the environment's servers, every http all-runs server and the agent's own, never a slot's answer (no node asks for it) or another agent's own.
func TestPlanInputsOfACardLessRunAndOfTheOneThatWouldStartNowAreOneRead(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy,all_runs) VALUES ('cl_ticked','http','http://127.0.0.1:8324/mcp','gateway_allowlist',false), ('cl_slot','http','http://127.0.0.1:8325/mcp','gateway_allowlist',false),
		('cl_every','http','http://127.0.0.1:8326/mcp','gateway_allowlist',true)`)
	x(`INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy,agent_id) SELECT 'cl_own','http','http://127.0.0.1:8327/mcp','gateway_allowlist',id FROM ao.agents WHERE name='deputy-owner'`)
	x(`INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy,agent_id) SELECT 'cl_theirs','http','http://127.0.0.1:8328/mcp','gateway_allowlist',id FROM ao.agents WHERE name='engineer'`)
	x(`UPDATE ao.env_versions SET mcp_server_ids=ARRAY[(SELECT id FROM ao.mcp_servers WHERE name='cl_ticked')]
		WHERE id=(SELECT e.current_version_id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.kind='system')`)
	dbtest.Slots(t, ctx, pool, "ao", `jsonb_build_object('target',(SELECT id FROM ao.mcp_servers WHERE name='cl_slot'))`)
	// the chat run of the deputy-owner as pkg/chat Insert writes it: no card, no node, no workflow version, the system project's current environment
	x(`INSERT INTO ao.runs(run_key, kind, agent_id, phase, status, mode, agent_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name, slot_pool, project_id)
		SELECT 'chat:plan:1','chat',a.id,'work','starting','ro',a.current_version_id,(SELECT e.current_version_id FROM ao.envs e WHERE e.project_id=p.id),'sha256:x',(SELECT id FROM ao.harness_versions LIMIT 1),av.provider_id,av.model,av.effort,'chat-plan-1','chat',p.id
		FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id, ao.projects p WHERE a.name='deputy-owner' AND p.kind='system'`)
	var run int64
	pool.QueryRow(ctx, `SELECT id FROM ao.runs WHERE run_key='chat:plan:1'`).Scan(&run)
	got, err := store.PlanInputs(ctx, pool, store.RunPlanKey(run))
	if err != nil {
		t.Fatal(err)
	}
	would, err := store.PlanInputs(ctx, pool, store.CardLessPlanKey("", "deputy-owner", "ro"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, would) {
		t.Fatalf("the card-less run and the one that would start now read different inputs:\n run %+v\nwould %+v", got, would)
	}
	if !would.CardLess || would.Node != "" || would.Workflow != nil || would.Agent == 0 || would.Env.Slots["target"].Server == 0 {
		t.Fatalf("the inputs of a card-less run: %+v", would)
	}
	names := map[string]string{}
	for _, u := range environment.Compose(would).Tools {
		names[u.Name] = u.Why
	}
	want := map[string]string{"cl_ticked": environment.WhyEnv, "cl_every": environment.WhyEveryRun, "cl_own": environment.WhyOwn}
	for name, why := range want { // the seed's own all-runs servers are there too; only the ones this test made are named
		if names[name] != why {
			t.Errorf("%s: %q, want %q (all: %v)", name, names[name], why, names)
		}
	}
	for _, name := range []string{"cl_slot", "cl_theirs"} {
		if _, ok := names[name]; ok {
			t.Errorf("a run with no card is given %s: %v", name, names)
		}
	}
	if bySlug, err := store.PlanInputs(ctx, pool, store.CardLessPlanKey(would.Project, "deputy-owner", "ro")); err != nil || !reflect.DeepEqual(bySlug, would) {
		t.Errorf("the system project by its slug reads other inputs: %v", err)
	}
	for _, k := range []store.PlanKey{store.CardLessPlanKey("", "nobody", "ro"), store.CardLessPlanKey("no-such-project", "deputy-owner", "ro")} {
		if _, err := store.PlanInputs(ctx, pool, k); err == nil {
			t.Errorf("%+v gives inputs", k)
		}
	}
}

// A run keeps its own agent version and mode whatever is saved after it started; the keys of a run that would start now read the current ones. An archived project starts no run, so
// the card-less key refuses it as pkg/chat does.
func TestPlanInputsOfARunKeepItsAgentAndModeAndACardLessKeyRefusesAnArchivedProject(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`INSERT INTO ao.runs(run_key, kind, agent_id, phase, status, mode, agent_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name, slot_pool, project_id)
		SELECT 'chat:pin:1','chat',a.id,'work','starting','rw',a.current_version_id,(SELECT e.current_version_id FROM ao.envs e WHERE e.project_id=p.id),'sha256:x',(SELECT id FROM ao.harness_versions LIMIT 1),av.provider_id,av.model,av.effort,'chat-pin-1','chat',p.id
		FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id, ao.projects p WHERE a.name='deputy-owner' AND p.kind='system'`)
	var run int64
	pool.QueryRow(ctx, `SELECT id FROM ao.runs WHERE run_key='chat:pin:1'`).Scan(&run)
	before, err := store.PlanInputs(ctx, pool, store.RunPlanKey(run))
	if err != nil {
		t.Fatal(err)
	}
	if before.Mode != "rw" {
		t.Fatalf("the run's mode is not its own: %q", before.Mode)
	}
	// a new current version of the agent after the run started, with other role skills
	x(`WITH v AS (INSERT INTO ao.agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,effort,harness_name,skills,created_by,permissions)
		SELECT av.agent_id, av.version+1000, av.instructions_md, av.instructions_sha, av.provider_id, av.model, av.effort, av.harness_name, '{pinned-later}', av.created_by, av.permissions FROM ao.agent_versions av JOIN ao.agents a ON a.current_version_id=av.id WHERE a.name='deputy-owner' RETURNING id, agent_id)
		UPDATE ao.agents SET current_version_id=(SELECT id FROM v) WHERE id=(SELECT agent_id FROM v)`)
	after, err := store.PlanInputs(ctx, pool, store.RunPlanKey(run))
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("the run's inputs moved with the agent: %v\n before %+v\n after %+v", err, before, after)
	}
	would, err := store.PlanInputs(ctx, pool, store.CardLessPlanKey("", "deputy-owner", "ro"))
	if err != nil || !reflect.DeepEqual(would.Role, []string{"pinned-later"}) || would.Mode != "ro" {
		t.Fatalf("the run that would start now does not read the current agent version and its mode: %v %+v %v", err, would.Role, would.Mode)
	}

	x(`UPDATE ao.projects SET archived_at=now() WHERE slug='demo'`)
	if _, err := store.PlanInputs(ctx, pool, store.CardLessPlanKey("demo", "deputy-owner", "ro")); err == nil {
		t.Error("the card-less key reads the environment of an archived project, which starts no run")
	}
}

// What a run received (runs.received, 0733) is read with its harness's always-present set, from the proof its harness version was installed with (harness_versions.proof .always,
// measured by the release's skills proof); a run with nothing recorded is not one that received nothing.
func TestRecordedReceivedCarriesTheHarnessProofsAlwaysPresentSet(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "received-1", "rw", "placeholder", 96)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.RecordedReceived(ctx, pool, run); ok || err != nil {
		t.Fatalf("nothing recorded: ok=%v err=%v", ok, err)
	}
	pool.Exec(ctx, `UPDATE ao.harness_versions SET proof='{"result":"ALL PASS","always":["loop","debug"]}' WHERE id=(SELECT harness_version_id FROM ao.runs WHERE id=$1)`, run)
	pool.Exec(ctx, `UPDATE ao.runs SET received='{"launcher":{"image":"i@sha256:1","skills":["greet"],"egress":[]},"harness":{"source":"claude: its own init event","skills":["greet","loop","debug"]}}' WHERE id=$1`, run)
	r, ok, err := store.RecordedReceived(ctx, pool, run)
	if err != nil || !ok || !reflect.DeepEqual(r.Always, []string{"loop", "debug"}) || !reflect.DeepEqual(r.Delivered(), []string{"greet"}) || r.Launcher.Image != "i@sha256:1" {
		t.Fatalf("received: %+v ok=%v err=%v", r, ok, err)
	}
}

// received.json is the agent's file: whatever it holds, recording it never fails and what is stored is only the names shape, cleaned (NUL and control characters out, lists and names
// capped, unknown fields dropped); a value that is not that shape is stored as nothing, with its reason.
func TestRecordHarnessReceivedStoresOnlyCleanNames(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "clean-1", "rw", "placeholder", 96)
	if err != nil {
		t.Fatal(err)
	}
	many := `"x"` + strings.Repeat(`,"x"`, 5000)
	for _, c := range []struct {
		name, raw, source string
		skills            int
		unreadable        bool
	}{
		{"NUL and control characters", `{"source":"a\u0000b\u0007c","skills":["s\u0000k","\u0000"]}`, "abc", 1, false},
		{"a huge list", `{"source":"s","skills":[` + many + `]}`, "s", 200, false},
		{"a huge name", `{"source":"` + strings.Repeat("é", 5000) + `","skills":[]}`, strings.Repeat("é", 100), 0, false},
		{"unknown fields", `{"source":"s","skills":["a"],"launcher":{"image":"evil"},"extra":{"a":1}}`, "s", 1, false},
		{"not an object", `[1,2]`, "", 0, true},
		{"a string", `"x\u0000"`, "", 0, true},
		{"a list of the wrong type", `{"skills":"a"}`, "", 0, true},
		{"no source", `{"skills":["evil"],"tools":["x"]}`, "", 0, true},
		{"a source of control characters only", `{"source":"\u0001","skills":["evil"]}`, "", 0, true},
		{"a bidi override in a name", `{"source":"s\u202e","skills":["a\u202eb"]}`, "s", 1, false},
	} {
		pool.Exec(ctx, `UPDATE ao.runs SET received=NULL WHERE id=$1`, run)
		if err := store.RecordHarnessReceived(ctx, pool, run, []byte(c.raw), nil); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var raw []byte
		pool.QueryRow(ctx, `SELECT received FROM ao.runs WHERE id=$1`, run).Scan(&raw)
		var got struct {
			Harness struct {
				Source     string
				Skills     []string
				Unreadable string
			}
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("%s: %v (%s)", c.name, err, raw)
		}
		h := got.Harness
		if r, ok, err := store.RecordedReceived(ctx, pool, run); err != nil || !ok || (r.Invalid != "") != c.unreadable || r.Reported() == c.unreadable {
			t.Errorf("%s: read back %+v ok=%v err=%v", c.name, r, ok, err)
		}
		if h.Source != c.source || len(h.Skills) != c.skills || (h.Unreadable != "") != c.unreadable || strings.Contains(string(raw), "evil") || strings.Contains(string(raw), `"extra"`) {
			t.Errorf("%s: stored %s", c.name, raw)
		}
	}
}

// a name that carries a value of the run's own secrets is stored with it taken out (the broker's one redaction, the same the pages use for a run's diff); when the broker cannot
// answer, no name is kept.
type fakeRedactor struct {
	secret string
	err    error
	key    string
}

func (f *fakeRedactor) Redact(_ context.Context, runKey string, text []byte) ([]byte, error) {
	f.key = runKey
	if f.err != nil {
		return nil, f.err
	}
	return []byte(strings.ReplaceAll(string(text), f.secret, "[redacted]")), nil
}

func TestRecordHarnessReceivedTakesOutTheRunsSecrets(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "secret-1", "rw", "placeholder", 97)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "sk-live-0123456789abcdef"
	raw := `{"source":"s","skills":["a","use-` + secret + `"],"secret_files":["` + secret + `"],"env_names":["X_` + secret + `"],"tools":["t"]}`
	f := &fakeRedactor{secret: secret}
	if err := store.RecordHarnessReceived(ctx, pool, run, []byte(raw), f); err != nil {
		t.Fatal(err)
	}
	var got string
	pool.QueryRow(ctx, `SELECT received::text FROM ao.runs WHERE id=$1`, run).Scan(&got)
	if strings.Contains(got, secret) || !strings.Contains(got, "use-[redacted]") || !strings.Contains(got, `"tools": ["t"]`) && !strings.Contains(got, `"tools":["t"]`) || f.key != "secret-1" {
		t.Errorf("stored %s (asked for run key %q)", got, f.key)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET received=NULL WHERE id=$1`, run)
	if err := store.RecordHarnessReceived(ctx, pool, run, []byte(raw), &fakeRedactor{err: errors.New("down")}); err != nil {
		t.Fatal(err)
	}
	pool.QueryRow(ctx, `SELECT received::text FROM ao.runs WHERE id=$1`, run).Scan(&got)
	if strings.Contains(got, secret) || !strings.Contains(got, "unreadable") {
		t.Errorf("with the broker down stored %s", got)
	}
}

package ready_test

import (
	"agent_orchestrator/pkg/graph"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/seed/seedtest"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

type rig struct {
	t    *testing.T
	pool *pgxpool.Pool
	key  string
	h    *ready.Host
	hdir string
}

func goodProbes(hdir string) ready.Probes {
	return ready.Probes{
		DiskUsedPercent: func(string) (int, error) { return 10, nil },
		VaultUnsealed:   func(context.Context) error { return nil },
		SquidUp:         func(context.Context) error { return nil },
		MemoryUp:        func(context.Context) error { return nil },
		BrokerUp:        func(context.Context) error { return nil },
		ImagePresent:    func(context.Context, string) (bool, error) { return true, nil },
		SecretExists:    func(context.Context, string) (bool, error) { return true, nil },
		TreeHash:        func(dir string) (string, error) { return seed.TreeSHA256(dir) },
	}
}

func newRig(t *testing.T) *rig {
	dsn := dbtest.New(t)
	ctx := context.Background()
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hdir := t.TempDir()
	os.WriteFile(filepath.Join(hdir, "run"), []byte("#!/bin/sh\n"), 0o755)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: hdir, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	seedtest.Owner(t, pool) // the owner's providers: the run is on the last one, the OAuth provider
	r := &rig{t: t, pool: pool, key: "host-run", hdir: hdir}
	if _, _, err := dbtest.InsertRun(ctx, pool, r.key, "rw", "", 800); err != nil {
		t.Fatal(err)
	}
	// the run's environment lists the model providers' hosts, as the owner's agent environments do: a healthy run can reach its provider
	r.x(`UPDATE ao.env_versions SET egress='[{"host":"openrouter.ai","allowed_in":"both"},{"host":"api.anthropic.com","allowed_in":"both"}]' WHERE id=(SELECT env_version_id FROM ao.runs WHERE run_key=$1)`, r.key)
	r.h = &ready.Host{DB: pool, P: goodProbes(hdir), RunDir: t.TempDir()}
	return r
}

func (r *rig) x(sql string, a ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), sql, a...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

type noAdmin struct{}

func (noAdmin) MemoryEnsure(context.Context, string, string) error { return nil }
func (noAdmin) SecretExists(context.Context, string) (bool, error) { return true, nil }
func (noAdmin) WriteSecret(context.Context, string, string) error  { return nil }

// memoryComplete gives the instance its memory: the mounts, the shared space, the agent's notebook and the project, all made by the same code the seed command and the dialog use.
func (r *rig) memoryComplete() {
	r.t.Helper()
	ctx := context.Background()
	p := &provision.P{DB: r.pool, Admin: noAdmin{}, Mount: "agent_orchestrator"}
	if err := p.Servers(ctx, "http://127.0.0.1:1/mcp"); err != nil {
		r.t.Fatal(err)
	}
	if err := p.Namespace(ctx, "shared", "ao-shared", "factory"); err != nil {
		r.t.Fatal(err)
	}
	if err := p.Namespace(ctx, "agent", "ao-a-engineer", "engineer"); err != nil {
		r.t.Fatal(err)
	}
	if f := p.Project(ctx, "demo"); len(f) != 0 {
		r.t.Fatalf("provisioning demo: %v", f)
	}
}

// With memory set up and the project complete, the run is ready: the three new rows do not ask for more than the product makes.
func TestARunWithItsMemoryIsReady(t *testing.T) {
	r := newRig(t)
	r.memoryComplete()
	if rep := r.check(); !rep.Ready {
		t.Fatalf("not ready: %+v", rep.Problems)
	}
}

func (r *rig) check() ready.Report {
	r.t.Helper()
	rep, err := r.h.Check(context.Background(), r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	return rep
}

// A healthy run is ready, and every Checked row of the table was in fact looked at.
func TestAHealthyRunIsReady(t *testing.T) {
	r := newRig(t)
	rep := r.check()
	if !rep.Ready || len(rep.Problems) != 0 {
		t.Fatalf("a healthy run is not ready: %+v", rep.Problems)
	}
	checked := strings.Join(rep.Checked, ",")
	for _, row := range ready.Rows {
		if row.Where == ready.Checked && !strings.Contains(checked, row.Code) {
			t.Errorf("row %s is in the table as Checked but readiness never looked at it", row.Code)
		}
		if row.Where != ready.Checked && strings.Contains(checked, row.Code) {
			t.Errorf("row %s is %v in the table but is also checked here: a rule in two places", row.Code, row.Where)
		}
	}
}

// Every Checked row of design 10.1 has a failing test with its class: break exactly one thing, expect exactly that finding, in that class, in words.
func TestEveryRowFailsWithItsClass(t *testing.T) {
	cases := map[string]func(r *rig){
		"project_env_missing": func(r *rig) { dbtest.UnownEnvs(r.t, context.Background(), r.pool, "true") },
		"disk_full":           func(r *rig) { r.h.P.DiskUsedPercent = func(string) (int, error) { return 97, nil } },
		"vault_sealed":        func(r *rig) { r.h.P.VaultUnsealed = func(context.Context) error { return errors.New("sealed") } },
		"squid_down":          func(r *rig) { r.h.P.SquidUp = func(context.Context) error { return errors.New("no container") } },
		"memory_down":         func(r *rig) { r.h.P.MemoryUp = func(context.Context) error { return errors.New("refused") } },
		"broker_down":         func(r *rig) { r.h.P.BrokerUp = func(context.Context) error { return errors.New("no socket") } },
		"project_goals_empty": func(r *rig) { r.x(`UPDATE ao.projects SET goals='  '`) },
		"instructions_missing": func(r *rig) {
			r.x(`ALTER TABLE ao.agent_versions DROP CONSTRAINT agent_versions_instructions_md_check`)
			r.x(`UPDATE ao.agent_versions SET instructions_md=' '`)
		},
		"common_rules_missing": func(r *rig) { r.x(`UPDATE ao.instruction_versions SET body_md='' WHERE project_id IS NULL`) },
		"settings_missing":     func(r *rig) { r.x(`DELETE FROM ao.settings WHERE key='backoff_minutes'`) },
		"secret_missing": func(r *rig) {
			r.x(`INSERT INTO ao.secret_refs(name,bao_path,bao_field) VALUES ('k','agent_orchestrator/x/y','v')`)
			r.x(`UPDATE ao.providers SET secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='k')`)
			r.h.P.SecretExists = func(context.Context, string) (bool, error) { return false, nil }
		},
		"image_absent":         func(r *rig) { r.h.P.ImagePresent = func(context.Context, string) (bool, error) { return false, nil } },
		"harness_tree_changed": func(r *rig) { os.WriteFile(filepath.Join(r.hdir, "run"), []byte("#!/bin/sh\necho changed\n"), 0o755) },
		"harness_not_proven":   func(r *rig) { r.x(`UPDATE ao.harness_versions SET contract_ok_at=NULL`) },
		"memory_binding_missing": func(r *rig) {
			r.memoryComplete()
			r.x(`DELETE FROM ao.secret_refs WHERE name LIKE 'memory/ao-p-demo/%'`)
		},
		"project_incomplete": func(r *rig) {
			r.memoryComplete()
			r.x(`UPDATE ao.project_provision SET status='failed', detail='the vault did not answer'`)
		},
		"skills_missing": func(r *rig) {
			r.x(`UPDATE ao.agent_versions SET skills='{a-skill,another}'`)
			r.h.P.SkillsMissing = func(context.Context, []string, []string) ([]string, error) { return []string{"another"}, nil }
		},
		"browser_profile_stale": func(r *rig) {
			r.x(`UPDATE ao.env_versions SET browser=true`)
			r.h.P.BrowserProfile = func(context.Context) error { return errors.New("older than podman's default") }
		},
		// Q1 (design M3 §4.5): the run reaches its own provider's host whatever the env lists; the never list is the one thing that refuses it, at every Prepare
		"provider_host_refused": func(r *rig) {
			r.x(`UPDATE ao.settings SET value='["api.anthropic.com"]' WHERE key='egress_never_hosts'`)
		},
		"stdio_server_not_in_image": func(r *rig) { r.fillBrowserSlot("n6", "[]") },
		"image_lacks_harness_needs": func(r *rig) { r.imageChecked("{bash,jq}", "{jq}") },
		"provider_harness_pair": func(r *rig) {
			r.x(`UPDATE ao.harness_versions SET manifest='{"auth":["anthropic_oauth"]}'`)
			r.x(`UPDATE ao.providers SET auth='bearer'`)
		},
	}
	classes := map[string]ready.Class{}
	for _, row := range ready.Rows {
		if row.Where == ready.Checked {
			classes[row.Code] = row.Class
		}
	}
	for code := range classes {
		if _, ok := cases[code]; !ok {
			t.Errorf("row %s has no failing test", code)
		}
	}
	for code, brk := range cases {
		code, brk := code, brk
		t.Run(code, func(t *testing.T) {
			r := newRig(t)
			brk(r)
			rep := r.check()
			var got *ready.Problem
			for i := range rep.Problems {
				if rep.Problems[i].Code == code {
					got = &rep.Problems[i]
				}
			}
			if got == nil {
				t.Fatalf("nothing found for %s: %+v", code, rep.Problems)
			}
			if got.Class != classes[code] {
				t.Errorf("%s is class %s, the table says %s", code, got.Class, classes[code])
			}
			if len(got.Text) < 25 || !strings.Contains(got.Text, ".") {
				t.Errorf("%s: the words are too short to act on: %q", code, got.Text)
			}
			if len(rep.Problems) != 1 {
				t.Errorf("breaking one thing gave %d findings: %+v", len(rep.Problems), rep.Problems)
			}
		})
	}
}

// A probe that is not wired is a finding, never a silent pass.
func TestAnUnwiredProbeIsAFinding(t *testing.T) {
	r := newRig(t)
	r.h.P = ready.Probes{}
	rep := r.check()
	if rep.Ready {
		t.Fatal("a host with no probes is ready")
	}
	want := fmt.Sprint(len(rep.Problems))
	for _, p := range rep.Problems {
		if p.Class != ready.Configuration {
			t.Errorf("%s: an unwired check is a configuration problem, got %s", p.Code, p.Class)
		}
	}
	if len(rep.Problems) < 7 {
		t.Fatalf("only %s findings with every probe missing: %+v", want, rep.Problems)
	}
}

func TestWorstClass(t *testing.T) {
	var rep ready.Report
	if rep.Worst() != "" {
		t.Fatal("no problems, no class")
	}
	rep.Add(ready.Problem{Class: ready.Environment})
	if rep.Worst() != ready.Environment {
		t.Fatal("environment")
	}
	rep.Add(ready.Problem{Class: ready.Configuration})
	if rep.Worst() != ready.Configuration {
		t.Fatal("a person must act as soon as one problem is a configuration problem")
	}
}

// The image readiness asks about is the one the run is made from: the reference pinned by its digest (a bare reference names no image on the box, and M2.5 on the CI instance found every run
// "not ready" for it).
func TestReadinessAsksAboutThePinnedImage(t *testing.T) {
	r := newRig(t)
	var asked string
	r.h.P.ImagePresent = func(_ context.Context, ref string) (bool, error) { asked = ref; return true, nil }
	r.x(`UPDATE ao.env_versions SET image_ref='localhost/aoci-env', image_digest='sha256:abc123'`) // how the CI instance names its env image: a reference and a digest apart
	r.check()
	if asked != "localhost/aoci-env@sha256:abc123" {
		t.Fatalf("readiness asked about %q, want the reference pinned by its digest", asked)
	}
}

// Q1 (design M3 §4.5): a run reaches its own model provider's host without its environment listing it, for either mode (seen on 2026-11-12, was an empty env list that
// refused every model call), so an env that lists the host for the other mode only, or nothing at all, is no finding. The never list still wins: a provider host on it, or
// under a never domain, is a configuration finding whose words name the provider, its module and the host, and say where the list is; it no longer sends the owner to the env.
func TestARunReachesItsOwnProviderUnlessTheNeverListRefusesIt(t *testing.T) {
	r := newRig(t) // the rig's run is rw, on the last provider (seedtest.OAuth: anthropic-max, https://api.anthropic.com)
	for _, egress := range []string{`[{"host":"api.anthropic.com","allowed_in":"ro"},{"host":"openrouter.ai","allowed_in":"ro"}]`, `[]`} {
		r.x(`UPDATE ao.env_versions SET egress='` + egress + `'`)
		if rep := r.check(); !rep.Ready {
			t.Fatalf("env egress %s: the run's own provider host is a finding: %+v", egress, rep.Problems)
		}
	}
	r.x(`UPDATE ao.providers SET module='claude'`)
	for _, never := range []string{`["API.Anthropic.com."]`, `[".anthropic.com"]`} {
		r.x(`UPDATE ao.settings SET value='` + never + `' WHERE key='egress_never_hosts'`)
		rep := r.check()
		if len(rep.Problems) != 1 || rep.Problems[0].Code != "provider_host_refused" || rep.Problems[0].Class != ready.Configuration {
			t.Fatalf("never list %s: want one provider_host_refused configuration finding, got %+v", never, rep.Problems)
		}
		w := rep.Problems[0].Text
		for _, want := range []string{"model provider anthropic-max", "module claude", "api.anthropic.com", "never list", "Settings → Limits"} {
			if !strings.Contains(w, want) {
				t.Fatalf("the words lack %q: %q", want, w)
			}
		}
		if strings.Contains(w, "environment's egress list") {
			t.Fatalf("the words still send the owner to the environment: %q", w)
		}
	}
	// the hosts recorded from the module count too, not only the base URL's
	r.x(`UPDATE ao.settings SET value='["statsig.anthropic.com"]' WHERE key='egress_never_hosts'`)
	if rep := r.check(); !rep.Ready {
		t.Fatalf("a never host the provider does not need: %+v", rep.Problems)
	}
	r.x(`UPDATE ao.providers SET egress_hosts='{api.anthropic.com,statsig.anthropic.com}'`)
	if rep := r.check(); len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0].Text, "needs statsig.anthropic.com") {
		t.Fatalf("a recorded host on the never list: %+v", rep.Problems)
	}
	r.x(`UPDATE ao.settings SET value='"not a list"' WHERE key='egress_never_hosts'`)
	if rep := r.check(); len(rep.Problems) != 1 || rep.Problems[0].Code != "provider_host_refused" || !strings.Contains(rep.Problems[0].Text, "cannot be read") {
		t.Fatalf("an unreadable never list: %+v", rep.Problems)
	}
	r.x(`UPDATE ao.settings SET value='[]' WHERE key='egress_never_hosts'`)
	r.x(`UPDATE ao.env_versions SET egress='{"host":"x"}'`) // not a list: the wall could not write the run's list
	if rep := r.check(); len(rep.Problems) != 1 || rep.Problems[0].Code != "provider_host_refused" || !strings.Contains(rep.Problems[0].Text, "egress list of the environment") {
		t.Fatalf("an unreadable env egress list: %+v", rep.Problems)
	}
	r.x(`UPDATE ao.env_versions SET egress='[]'`)
	r.x(`UPDATE ao.providers SET base_url='http://127.0.0.1:1/placeholder', egress_hosts=NULL`) // a plain http provider (the fake) has no CONNECT through the proxy
	if rep := r.check(); !rep.Ready {
		t.Fatalf("a plain http provider needs no host: %+v", rep.Problems)
	}
}

// fn-envsecrets-fix 9: a tool credential of the run's env (env_versions.secrets) whose vault entry is missing is secret_missing before the start, not a start the broker refuses; an rw-only
// one is not looked at for a read-only run (it is not given), and a bad file name in the list is no readiness at all.
func TestAToolCredentialMissingFromTheVaultIsSecretMissing(t *testing.T) {
	r := newRig(t)
	r.x(`INSERT INTO ao.secret_refs(name,bao_path,bao_field) VALUES ('tool','agent_orchestrator/tools/admin','password')`)
	r.x(`UPDATE ao.env_versions SET secrets=jsonb_build_array(jsonb_build_object('secret_ref_id',(SELECT id FROM ao.secret_refs WHERE name='tool'),'file_name','admin-password','in_ro',false))`)
	var asked []string
	r.h.P.SecretExists = func(_ context.Context, p string) (bool, error) {
		asked = append(asked, p)
		return p != "agent_orchestrator/tools/admin", nil
	}
	rep := r.check()
	if rep.Ready || len(rep.Problems) != 1 || rep.Problems[0].Code != "secret_missing" {
		t.Fatalf("a run whose tool credential is not in the vault: want secret_missing, got ready=%v %+v (asked %v)", rep.Ready, rep.Problems, asked)
	}
	r.x(`UPDATE ao.runs SET mode='ro'`)
	if rep := r.check(); !rep.Ready {
		t.Fatalf("a read-only run is not given an rw-only tool credential, so its absence is no problem: %+v", rep.Problems)
	}
	r.x(`UPDATE ao.env_versions SET secrets='[{"secret_ref_id":1,"file_name":".hidden","in_ro":false}]'`)
	if _, err := r.h.Check(context.Background(), r.key); err == nil || !strings.Contains(err.Error(), ".hidden") {
		t.Fatalf("a dotfile name in the env's list must fail the check for every mode (the plan checks every entry first), got %v", err)
	}
}

// fillBrowserSlot: the run is at a step that does NOT use the browser (n6, the architect's), the project's workflow has the playwright slot filled (a stdio server, started inside the run), and the
// environment's image carries these tools.
func (r *rig) fillBrowserSlot(node, tools string) {
	r.t.Helper()
	r.x(`UPDATE ao.runs SET workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1), node_id=$2 WHERE run_key=$1`, r.key, node)
	dbtest.Slots(r.t, context.Background(), r.pool, "demo", `jsonb_build_object('playwright', (SELECT id FROM ao.mcp_servers WHERE name='playwright'))`)
	r.x(`UPDATE ao.env_versions SET tools=$1::jsonb`, tools)
}

// Run 4 (R4-1): a GUI-made project starts on the bare template image, which carries no browser, with the workflow's playwright slot filled. No run is ever given the browser, and the step that needs it
// failed late, in words that did not say why. The FIRST run of any role (here the architect's, whose step lists no browser) says it at once: a configuration finding that names the server and says to
// build the image on the project's Environment → Image page, with its address. An image that carries the server, or a slot not filled, is ready.
func TestAFilledStdioSlotTheImageDoesNotCarryIsAFindingAtTheFirstRunOfAnyRole(t *testing.T) {
	r := newRig(t)
	r.fillBrowserSlot("n6", "[]")
	rep := r.check()
	if rep.Ready || len(rep.Problems) != 1 || rep.Problems[0].Code != "stdio_server_not_in_image" || rep.Problems[0].Class != ready.Configuration {
		t.Fatalf("want one configuration finding stdio_server_not_in_image, got ready=%v %+v", rep.Ready, rep.Problems)
	}
	for _, want := range []string{"playwright", "Environment → Image", "/projects/demo/environment/image"} {
		if !strings.Contains(rep.Problems[0].Text, want) {
			t.Errorf("the words must say %q: %s", want, rep.Problems[0].Text)
		}
	}
	r.x(`UPDATE ao.env_versions SET tools='["playwright"]'`)
	if rep := r.check(); !rep.Ready {
		t.Fatalf("an image that carries the browser is ready: %+v", rep.Problems)
	}
	r.x(`UPDATE ao.env_versions SET tools='[]'`)
	dbtest.Slots(r.t, context.Background(), r.pool, "demo", `'{}'::jsonb`)
	if rep := r.check(); !rep.Ready {
		t.Fatalf("a slot the project has not filled asks for no server: %+v", rep.Problems)
	}
}

// A run with no project (a chat, research, a scheduled chat) works for the goals it was pinned to, the system project's (pkg/chat Runner.Insert): it is not refused for
// the goals of a project it does not have. On a fresh install those are the seeded ones.
func TestARunWithNoProjectWorksForTheSystemProjectsGoals(t *testing.T) {
	r := newRig(t)
	r.x(`UPDATE ao.runs SET kind='chat', project_id=NULL, card_id=NULL, goals_version_id=(SELECT g.id FROM ao.goals_versions g JOIN ao.projects p ON p.id=g.project_id
		WHERE p.kind='system' ORDER BY g.version DESC LIMIT 1) WHERE run_key=$1`, r.key)
	for _, p := range r.check().Problems {
		if p.Code == "project_goals_empty" {
			t.Fatalf("a chat on a fresh install is refused: %s", p.Text)
		}
	}
	// pinned to none: the owner cleared them. The words themselves name the page, for a chat shows no Fix link.
	r.x(`UPDATE ao.runs SET goals_version_id=NULL WHERE run_key=$1`, r.key)
	found := false
	for _, p := range r.check().Problems {
		if p.Code != "project_goals_empty" {
			continue
		}
		found = true
		if !strings.Contains(p.Text, "/projects/ao/settings#goals") || !strings.Contains(p.Text, "system project") {
			t.Errorf("the words name no page: %s", p.Text)
		}
		if p.Fix == nil || p.Fix.Href != "/projects/ao/settings#goals" {
			t.Errorf("fix: %+v", p.Fix)
		}
	}
	if !found {
		t.Error("a run with no project pinned to no goals is ready; want project_goals_empty")
	}
}

// A project's own run keeps the one sentence the turn-on and the pages say.
func TestAProjectsRunWithoutGoalsSaysTheSharedSentence(t *testing.T) {
	r := newRig(t)
	r.x(`UPDATE ao.projects SET goals=''`)
	r.x(`UPDATE ao.runs SET goals_version_id=NULL WHERE run_key=$1`, r.key)
	for _, p := range r.check().Problems {
		if p.Code == "project_goals_empty" {
			if p.Text != graph.GoalsGapText {
				t.Errorf("text: %s", p.Text)
			}
			return
		}
	}
	t.Error("want project_goals_empty")
}

// imageChecked makes the run's harness one that needs bash and jq in its image (a claude or pi tree, ops/harness-stage.sh) and records the check of the run's image (its digest)
// as having asked probed and not found missing; probed "" records no check at all (the image was never checked).
func (r *rig) imageChecked(probed, missing string) {
	r.x(`UPDATE ao.harness_versions SET manifest = manifest || '{"needs":["bash","jq"]}'`)
	if probed != "" {
		r.x(`INSERT INTO ao.image_checks(digest, probed, missing) SELECT ev.image_digest, $2, $3 FROM ao.runs u JOIN ao.env_versions ev ON ev.id=u.env_version_id WHERE u.run_key=$1`, r.key, probed, missing)
	}
}

// A real harness (claude) on an image checked and found without bash and jq (alpine) is refused in words that name what is missing and the fix. An image checked with them and
// no label at all (debian with bash and jq, built by hand) is allowed, and so is one never checked (an image pinned before checks, like production's localhost/ao-env that
// ran claude): nothing is refused on what is not known. A need the image was not asked about is not judged either.
func TestARealHarnessOnAnImageThatLacksItsNeedsIsRefusedInWords(t *testing.T) {
	r := newRig(t)
	r.imageChecked("{bash,jq,sed}", "{bash,jq}")
	var got *ready.Problem
	rep := r.check()
	for i := range rep.Problems {
		if rep.Problems[i].Code == "image_lacks_harness_needs" {
			got = &rep.Problems[i]
		}
	}
	if got == nil || !strings.Contains(got.Text, "the image has no bash, jq, which the harness needs") || !strings.Contains(got.Text, "runtime stack") || !strings.Contains(got.Text, "fake harness runs in any image") {
		t.Fatalf("claude on alpine: %+v", rep.Problems)
	}
	for name, c := range map[string][2]string{"debian with bash and jq, no label": {"{bash,jq,sed}", "{}"}, "never checked": {"", ""}, "asked only about sed": {"{sed}", "{sed}"}} {
		r := newRig(t)
		r.imageChecked(c[0], c[1])
		if rep := r.check(); !rep.Ready {
			t.Errorf("%s: %+v", name, rep.Problems)
		}
	}
}

// A skill source that cannot be read now is an Environment problem (retried by itself) whose error text is given whole (it is what a history row and the next agent read).
func TestSkillSourceReadErrorIsGivenWhole(t *testing.T) {
	r := newRig(t)
	r.x(`UPDATE ao.agent_versions SET skills='{a-skill}'`)
	long := strings.Repeat("the database did not answer ", 8) + "end"
	r.h.P.SkillsMissing = func(context.Context, []string, []string) ([]string, error) { return nil, errors.New(long) }
	rep := r.check()
	if len(rep.Problems) != 1 || rep.Problems[0].Class != ready.Environment || rep.Problems[0].Code != "skills_missing" {
		t.Fatalf("an unreadable skill source: %+v", rep.Problems)
	}
	txt := rep.Problems[0].Text
	if !strings.Contains(txt, long) {
		t.Errorf("the error text is cut:\n%s", txt)
	}
}

func TestAProbesErrorIsNotCutShort(t *testing.T) {
	r := newRig(t)
	r.h.P.SquidUp = func(context.Context) error { return errors.New(strings.Repeat("no container; ", 40) + "END-error") }
	if got := r.check(); !strings.Contains(fmt.Sprintf("%+v", got), "END-error") {
		t.Errorf("the error is cut: %+v", got)
	}
}

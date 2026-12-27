package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/contract"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The Skills hook of the walled launcher (design v3 M4 §6.1): one read-only mount per skill of the run's recorded plan, each the skill's folder in its source's export at the
// commit; the run row records the commits (skill_commits, and skills_commit for local), and a run prepared again after main moved keeps its commit. An agent with skill_write
// is given a clone on skill/<card>/<agent> and one without gets none. A run with no recorded plan is refused in words. And `ao skills seed` (below) lists the role's skills.
func TestTheRunMountsThePlansSkillsAtItsCommitsAndOnlySkillWriteGetsAClone(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	d := t.TempDir()
	script, _ := filepath.Abs("../../ops/skills/skills.sh")
	t.Setenv("AO_SKILLS_DIR", d)
	t.Setenv("AO_SKILLS_SCRIPT", script)
	t.Setenv("AO_DSN", os.Getenv("AO_TEST_DSN"))
	pod := t.TempDir() // the clone of a skill_write run asks podman whether the take-back's image is there (skills.sh needimage): here it is
	os.WriteFile(filepath.Join(pod, "podman"), []byte("#!/bin/sh\n[ \"$1 $2\" = \"image exists\" ] && exit 0\nexit 99\n"), 0o755)
	t.Setenv("PATH", pod+string(os.PathListSeparator)+os.Getenv("PATH"))
	st := skillStore()
	if st == nil {
		t.Fatal("no store")
	}
	head, err := st.Seed(ctx, "../../seed/shared/skills")
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "skills-1", "ro", "placeholder", 94)
	if err != nil {
		t.Fatal(err)
	}
	runDir := t.TempDir()
	hook := skillMounts(pool, st, runDir)
	sp := contract.WakeSpec{RunKey: "skills-1", Name: "ctr-1", CardKey: "DEMO-94", Agent: "engineer"}
	if _, err := hook(ctx, sp); err == nil || !strings.Contains(err.Error(), "no recorded plan") {
		t.Fatalf("a run with no recorded plan: %v", err)
	}
	pool.Exec(ctx, `UPDATE ao.agent_versions SET skills='{sw-dev,engine-hardening}'`)
	dbtest.RecordPlan(t, ctx, pool, "skills-1")
	m, err := hook(ctx, sp)
	want := []launcher.SkillMount{{Name: "sw-dev", HostDir: filepath.Join(st.Export, head, "sw-dev")}, {Name: "engine-hardening", HostDir: filepath.Join(st.Export, head, "engine-hardening")}}
	if err != nil || !reflect.DeepEqual(m.Skills, want) || m.Write != "" {
		t.Fatalf("hook: %+v %v\nwant %+v", m, err, want)
	}
	var rec, commits string
	pool.QueryRow(ctx, `SELECT skills_commit, skill_commits::text FROM ao.runs WHERE id=$1`, run).Scan(&rec, &commits)
	if rec != head || commits != `{"local": "`+head+`"}` {
		t.Errorf("the run row records %q and %s, the commit is %q", rec, commits, head)
	}
	if _, err := st.Save(ctx, "sw-dev", "---\nname: sw-dev\ndescription: changed\n---\n", "test"); err != nil {
		t.Fatal(err)
	}
	if m, err = hook(ctx, sp); err != nil || !reflect.DeepEqual(m.Skills, want) {
		t.Fatalf("after main moved, the run's mounts moved too: %+v %v", m.Skills, err)
	}
	pool.Exec(ctx, `UPDATE ao.agent_versions SET skill_write=true`)
	if m, err = hook(ctx, sp); err != nil || m.Write != filepath.Join(runDir, "ctr-1", "skills-new") {
		t.Fatalf("skill_write: %+v %v", m, err)
	}
	if _, err := os.Stat(filepath.Join(m.Write, "sw-dev", "SKILL.md")); err != nil {
		t.Errorf("the clone lacks the skills: %v", err)
	}
}

// A skill is mounted only from a plain folder of its export (a folder that is a symbolic link could point at a file of this box), and two skills of one name cannot share
// /skills/<name>: both are refused in words, never mounted in part.
func TestPlaceSkillsRefusesALink(t *testing.T) {
	exp := t.TempDir()
	os.MkdirAll(filepath.Join(exp, "greet"), 0o755)
	os.Symlink("/etc", filepath.Join(exp, "linked"))
	m, commits, err := placeSkills([]domain.ResolvedSkill{{Source: "local", Name: "greet", Commit: "c1", ExportDir: exp}, {Source: "team", Name: "audit2", Commit: "c2", ExportDir: exp}})
	if err == nil || !strings.Contains(err.Error(), "team/audit2 cannot be mounted") {
		t.Fatalf("a missing folder: %+v %v %v", m, commits, err)
	}
	if _, _, err := placeSkills([]domain.ResolvedSkill{{Source: "team", Name: "linked", Commit: "c2", ExportDir: exp}}); err == nil {
		t.Fatal("a folder that is a symbolic link was mounted")
	}
	m, commits, err = placeSkills([]domain.ResolvedSkill{{Source: "local", Name: "greet", Commit: "c1", ExportDir: exp}})
	if err != nil || len(m.Skills) != 1 || m.Skills[0].HostDir != filepath.Join(exp, "greet") || commits["local"] != "c1" {
		t.Fatalf("one plain skill: %+v %v %v", m, commits, err)
	}
}

// A skill whose SKILL.md says user-invocable: false is mounted like any other and named in Hidden (claude leaves it out of its init event's list); one that says nothing, or
// true, is not.
func TestPlaceSkillsNamesTheHiddenOnes(t *testing.T) {
	exp := t.TempDir()
	for name, front := range map[string]string{"greet": "description: hi", "quiet": "description: q\nuser-invocable: false", "loud": "user-invocable: true"} {
		os.MkdirAll(filepath.Join(exp, name), 0o755)
		os.WriteFile(filepath.Join(exp, name, "SKILL.md"), []byte("---\nname: "+name+"\n"+front+"\n---\nbody user-invocable: false\n"), 0o644)
	}
	m, _, err := placeSkills([]domain.ResolvedSkill{{Source: "local", Name: "greet", ExportDir: exp}, {Source: "local", Name: "quiet", ExportDir: exp}, {Source: "team", Name: "loud", ExportDir: exp}})
	if err != nil || len(m.Skills) != 3 || !slices.Equal(m.Hidden, []string{"quiet"}) {
		t.Fatalf("hidden: %+v %v", m, err)
	}
}

// The launcher's half of runs.received is replaced on every prepare; the harness's half, which the engine adds when the run has exited, is kept.
func TestRecordGivenKeepsTheHarnessHalf(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "given-1", "ro", "placeholder", 95)
	if err != nil {
		t.Fatal(err)
	}
	gave := recordGiven(pool)
	sp := contract.WakeSpec{RunKey: "given-1"}
	if err := gave(ctx, sp, launcher.Given{Image: "a@sha256:1", Skills: []string{"x"}}); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET received=received || '{"harness":{"source":"fake"}}' WHERE id=$1`, run)
	gave(ctx, sp, launcher.Given{Image: "a@sha256:2"})
	var got string
	pool.QueryRow(ctx, `SELECT received::text FROM ao.runs WHERE id=$1`, run).Scan(&got)
	if got != `{"harness": {"source": "fake"}, "launcher": {"image": "a@sha256:2", "egress": null, "skills": null}}` {
		t.Errorf("received: %s", got)
	}
}

func TestSkillsSeedSetsTheListsOnlyWhereTheyAreEmpty(t *testing.T) {
	ctx := context.Background()
	dsn := dbtest.New(t)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	script, _ := filepath.Abs("../../ops/skills/skills.sh")
	t.Setenv("AO_SKILLS_DIR", t.TempDir())
	t.Setenv("AO_SKILLS_SCRIPT", script)
	t.Setenv("AO_DSN", dsn)
	pool.Exec(ctx, `UPDATE ao.agent_versions SET skills='{owners-own}' WHERE agent_id=(SELECT id FROM ao.agents WHERE name='tester')`) // the owner already chose
	var own []string                                                                                                                   // the project folders that carry a skill of their own (folders: SOURCES.md is a file)
	all, _ := filepath.Glob("../../ci/fixtures/projects/*/skills/*")
	for _, f := range all {
		if fi, err := os.Stat(f); err == nil && fi.IsDir() {
			own = append(own, f)
		}
	}
	if len(own) != 0 { // the guinea-pig project carries no skill of its own for now: the project learns its site separately
		t.Fatalf("expected no project skill in the seed, found %v", own)
	}
	slug := "demo" // a seed project with no skill folder
	if rc := skillsCmd(ctx, []string{"seed", "--seed-dir", "../../seed"}); rc != 0 {
		t.Fatalf("skills seed: %d", rc)
	}
	list := func(agent string) string {
		var s string
		pool.QueryRow(ctx, `SELECT array_to_string(av.skills, ',') FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name=$1`, agent).Scan(&s)
		return s
	}
	if got := list("reviewer"); got != "sw-dev,engine-hardening,agent-factory-practices,ci-pipeline" {
		t.Errorf("reviewer: %q", got)
	}
	if got := list("engineer"); got != "sw-dev,ci-pipeline" {
		t.Errorf("engineer: %q", got)
	}
	if got := list("tester"); got != "owners-own,ci-pipeline" { // the owner's stays, the skill new in this version is added
		t.Errorf("a list the owner set was replaced: %q", got)
	}
	var vers int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.agent_versions av JOIN ao.agents a ON a.id=av.agent_id WHERE a.name='reviewer'`).Scan(&vers)
	skillsCmd(ctx, []string{"seed", "--seed-dir", "../../seed"})
	var vers2 int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.agent_versions av JOIN ao.agents a ON a.id=av.agent_id WHERE a.name='reviewer'`).Scan(&vers2)
	if vers2 != vers {
		t.Errorf("a second seed made a new version: %d -> %d", vers, vers2)
	}
	var proj string
	pool.QueryRow(ctx, `SELECT array_to_string(skills, ',') FROM ao.projects WHERE slug=$1`, slug).Scan(&proj)
	if proj != "" {
		t.Errorf("a project with no skill folder lists skills: %q", proj)
	}
}

// A deploy runs `ao seed` and `ao skills seed` over a box that already has them. On a seeded box they write no config: no new version of any kind, and the export (what
// owner-config commits) is the same, byte for byte. Red before: the architect, whose role lists no skill, got a new, identical version at every deploy.
func TestDeploySeedsWriteNoConfigOnASeededBox(t *testing.T) {
	ctx := context.Background()
	dsn := dbtest.New(t)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	script, _ := filepath.Abs("../../ops/skills/skills.sh")
	t.Setenv("AO_SKILLS_DIR", t.TempDir())
	t.Setenv("AO_SKILLS_SCRIPT", script)
	t.Setenv("AO_DSN", dsn)
	deploy := func() {
		t.Helper()
		if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
			t.Fatal(err)
		}
		if rc := skillsCmd(ctx, []string{"seed", "--seed-dir", "../../seed"}); rc != 0 {
			t.Fatalf("skills seed: %d", rc)
		}
	}
	versions := func() (n int) {
		pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM ao.agent_versions)+(SELECT count(*) FROM ao.env_versions)+(SELECT count(*) FROM ao.workflow_versions)+(SELECT count(*) FROM ao.instruction_versions)`).Scan(&n)
		return
	}
	deploy() // the install
	v1, a := versions(), export(t, pool)
	deploy() // the next deploy
	v2, b := versions(), export(t, pool)
	if v2 != v1 {
		var who string
		pool.QueryRow(ctx, `SELECT string_agg(a.name||' v'||av.version||' ('||av.note||')', ', ') FROM ao.agent_versions av JOIN ao.agents a ON a.id=av.agent_id WHERE av.version>1 AND av.created_at>=(SELECT max(created_at) FROM ao.agent_versions)`).Scan(&who)
		t.Errorf("a second deploy wrote %d config version(s) (newest agent versions: %s)", v2-v1, who)
	}
	for n, x := range a {
		if !bytes.Equal(x, b[n]) {
			t.Errorf("%s changed at the second deploy:\n%s\n--- then\n%s", n, x, b[n])
		}
	}
	for n := range b {
		if _, ok := a[n]; !ok {
			t.Errorf("%s appeared at the second deploy", n)
		}
	}
}

func export(t *testing.T, pool *pgxpool.Pool) map[string][]byte {
	t.Helper()
	files, err := configexport.Export(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

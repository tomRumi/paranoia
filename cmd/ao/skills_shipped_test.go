package main

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

var fourAgents = []string{"deputy-owner", "engineer", "reviewer", "tester"}

type box struct {
	t    *testing.T
	ctx  context.Context
	pool *pgxpool.Pool
}

func newBox(t *testing.T) box {
	t.Helper()
	ctx := context.Background()
	dsn := dbtest.New(t)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	script, _ := filepath.Abs("../../ops/skills/skills.sh")
	t.Setenv("AO_SKILLS_DIR", t.TempDir())
	t.Setenv("AO_SKILLS_SCRIPT", script)
	t.Setenv("AO_DSN", dsn)
	return box{t, ctx, pool}
}

func (b box) deploy(seedDir string) {
	b.t.Helper()
	if rc := skillsCmd(b.ctx, []string{"seed", "--seed-dir", seedDir}); rc != 0 {
		b.t.Fatalf("skills seed: %d", rc)
	}
}

func (b box) list(agent string) (s string) {
	b.t.Helper()
	if err := b.pool.QueryRow(b.ctx, `SELECT array_to_string(av.skills,',') FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name=$1`, agent).Scan(&s); err != nil {
		b.t.Fatal(err)
	}
	return s
}

func (b box) setList(agent, skills string) {
	b.t.Helper()
	if _, err := b.pool.Exec(b.ctx, `UPDATE ao.agent_versions SET skills=$2::text[] WHERE id=(SELECT current_version_id FROM ao.agents WHERE name=$1)`, agent, "{"+skills+"}"); err != nil {
		b.t.Fatal(err)
	}
}

// installed is a box as the release before this one left it: the four agents list their old skills and the history holds nothing about ci-pipeline.
func (b box) installed() {
	b.setList("deputy-owner", "paranoia-admin,project-setup")
	b.setList("engineer", "sw-dev")
	b.setList("reviewer", "sw-dev,engine-hardening,agent-factory-practices")
	b.setList("tester", "engine-hardening")
}

func (b box) skips(agent string) (n int, words string) {
	b.t.Helper()
	if err := b.pool.QueryRow(b.ctx, `SELECT count(*), coalesce(max(summary),'') FROM ao.history WHERE action='skills.skipped' AND starts_with(summary, $1)`, withheldWords(agent, "ci-pipeline")).Scan(&n, &words); err != nil {
		b.t.Fatal(err)
	}
	return n, words
}

// library makes the git source "library" holding this box's skills, fetched.
func (b box) library() {
	b.t.Helper()
	st := skillStore()
	head, err := st.Head(b.ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	if err := os.CopyFS(st.MirrorRepo("library"), os.DirFS(st.Repo)); err != nil {
		b.t.Fatal(err)
	}
	if _, err := b.pool.Exec(b.ctx, `INSERT INTO ao.skill_sources(name,kind,url,head) VALUES ('library','git','https://library.example.test/skills.git',$1)`, head); err != nil {
		b.t.Fatal(err)
	}
}

// resolves mounts the skills of an engineer's run on demo, as the launcher does.
func (b box) resolves(key string, no int) {
	b.t.Helper()
	if _, _, err := dbtest.InsertRun(b.ctx, b.pool, key, "ro", "placeholder", no); err != nil {
		b.t.Fatal(err)
	}
	dbtest.RecordPlan(b.t, b.ctx, b.pool, key)
	m, err := skillMounts(b.pool, skillStore(), b.t.TempDir())(b.ctx, contract.WakeSpec{RunKey: key, Name: "ctr-" + key, CardKey: "DEMO-1", Agent: "engineer"})
	if err != nil {
		b.t.Fatalf("the run's skills: %v", err)
	}
	n := 0
	for _, s := range m.Skills {
		if s.Name == "ci-pipeline" {
			n++
		}
	}
	if n != 1 {
		b.t.Fatalf("the run mounts ci-pipeline %d times: %+v", n, m.Skills)
	}
}

// A fresh install holds the whole skill in the box's own source, file modes included, and the four agents list it.
func TestAFreshInstallHoldsTheShippedPipelineSkill(t *testing.T) {
	b := newBox(t)
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../seed")); err != nil {
		t.Fatal(err)
	}
	// the skill ships no executable file of its own: one is added here to see that the bit survives
	if err := os.WriteFile(filepath.Join(dir, "shared", "skills", "ci-pipeline", "templates", "probe.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.deploy(dir)
	out, _, err := skillStore().Mount(b.ctx)
	if err != nil {
		t.Fatal(err)
	}
	from := filepath.Join(dir, "shared", "skills", "ci-pipeline")
	files := func(root string) map[string]string {
		m := map[string]string{}
		if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			body, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			m[rel] = string(body)
			if info.Mode()&0o111 != 0 {
				m[rel] = "x:" + m[rel]
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return m
	}
	want, got := files(from), files(filepath.Join(out, "ci-pipeline"))
	if len(want) != 6 || len(got) != len(want) || !strings.HasPrefix(got["templates/probe.sh"], "x:") {
		t.Fatalf("exported %d files of %d", len(got), len(want))
	}
	for name, body := range want {
		if !bytes.Equal([]byte(got[name]), []byte(body)) {
			t.Errorf("%s differs in the export", name)
		}
	}
	for _, agent := range fourAgents {
		if got := b.list(agent); strings.Count(got, "ci-pipeline") != 1 {
			t.Errorf("%s: %s", agent, got)
		}
	}
	if got := b.list("architect"); got != "" {
		t.Errorf("architect: %s", got)
	}
}

// An update gives the skill to the four agents once and never a second skill of one name; what it did not give it says once, and what the owner takes away stays away.
func TestAnUpdateGivesThePipelineSkillOnceAndNeverTwoOfOneName(t *testing.T) {
	const seedDir = "../../seed"
	t.Run("an agent without it gets it", func(t *testing.T) {
		b := newBox(t)
		b.installed()
		b.deploy(seedDir)
		b.deploy(seedDir)
		for _, agent := range fourAgents {
			if got := b.list(agent); strings.Count(got, "ci-pipeline") != 1 {
				t.Errorf("%s: %s", agent, got)
			}
		}
		for _, agent := range fourAgents { // taken away, its only skill included
			b.setList(agent, "")
		}
		b.deploy(seedDir)
		b.deploy(seedDir)
		for _, agent := range fourAgents {
			if got := b.list(agent); strings.Contains(got, "ci-pipeline") {
				t.Errorf("%s got it back: %s", agent, got)
			}
		}
	})
	t.Run("an agent that holds it as local/ gets no second entry", func(t *testing.T) {
		b := newBox(t)
		b.installed()
		b.setList("engineer", "sw-dev,local/ci-pipeline")
		b.deploy(seedDir)
		if got := b.list("engineer"); got != "sw-dev,local/ci-pipeline" {
			t.Fatalf("engineer: %s", got)
		}
		b.setList("engineer", "sw-dev")
		b.deploy(seedDir)
		if got := b.list("engineer"); got != "sw-dev" {
			t.Fatalf("it came back: %s", got)
		}
	})
	t.Run("an agent that lists the library's gets no second", func(t *testing.T) {
		b := newBox(t)
		b.installed()
		b.setList("engineer", "sw-dev,library/ci-pipeline")
		b.deploy(seedDir)
		b.deploy(seedDir)
		if got := b.list("engineer"); got != "sw-dev,library/ci-pipeline" {
			t.Fatalf("engineer: %s", got)
		}
		if n, words := b.skips("engineer"); n != 1 || words != "engineer was not given the skill ci-pipeline: engineer lists library/ci-pipeline, and a run cannot hold two skills of one name" {
			t.Fatalf("history: %d %q", n, words)
		}
		if got := b.list("tester"); got != "engine-hardening,ci-pipeline" {
			t.Fatalf("tester: %s", got)
		}
		b.library()
		b.resolves("shipped-b", 96)
		b.setList("engineer", "sw-dev")
		b.deploy(seedDir)
		if got := b.list("engineer"); got != "sw-dev" {
			t.Fatalf("the library's was taken away and ours came: %s", got)
		}
	})
	for name, emptied := range map[string]bool{"a project lists the library's": false, "a project lists the library's and an agent's list is empty": true} {
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			b.installed()
			if emptied {
				b.setList("tester", "")
			}
			dbtest.ProjectSkills(t, b.ctx, b.pool, "demo", "library/ci-pipeline")
			b.deploy(seedDir)
			for _, agent := range fourAgents {
				if got := b.list(agent); strings.Contains(got, "ci-pipeline") {
					t.Errorf("%s: %s", agent, got)
				}
				if n, words := b.skips(agent); n != 1 || !strings.Contains(words, "project demo lists library/ci-pipeline") {
					t.Errorf("%s history: %d %q", agent, n, words)
				}
			}
			if got := b.list("tester"); got != "engine-hardening" {
				t.Errorf("tester: %s", got)
			}
			b.library()
			b.resolves("shipped-c", 97)
			// another lister does not make it new, and a list taken away does not bring it
			dbtest.ProjectSkills(t, b.ctx, b.pool, "demo")
			b.setList("engineer", "sw-dev,library/ci-pipeline")
			b.deploy(seedDir)
			b.setList("engineer", "sw-dev")
			b.deploy(seedDir)
			for _, agent := range fourAgents {
				if n, _ := b.skips(agent); n != 1 || strings.Contains(b.list(agent), "ci-pipeline") {
					t.Errorf("%s after the list went: %d skips, %s", agent, n, b.list(agent))
				}
			}
		})
	}
}

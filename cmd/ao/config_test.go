package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/skills"
)

// The skills reference of an export (R23 known risk): with the setting skills_repo it names that repository, so a restore can clone it at the commit; without, it keeps the box's
// own directory, and a restore says in words that skills were not restored. A repository it names is cloned at the commit by the import.
func TestConfigImportRestoresSkillsOnlyFromARepositoryTheExportNames(t *testing.T) {
	ctx := context.Background()
	settings := func(s string) map[string][]byte { return map[string][]byte{"settings.json": []byte(s)} }
	if r, err := configexport.SkillsRepo(ctx, settings(`{"ntfy_url": "http://127.0.0.1:1"}`), "/srv/x/skills/skills.git"); err != nil || r != "/srv/x/skills/skills.git" {
		t.Errorf("without skills_repo the export names %q (%v), not the box's own repository", r, err)
	}
	if r, err := configexport.SkillsRepo(ctx, settings(`{"skills_repo": "https://forge.example/org/skills.git"}`), "/srv/x/skills/skills.git"); err != nil || r != "https://forge.example/org/skills.git" {
		t.Errorf("with skills_repo the export names %q (%v)", r, err)
	}
	if r, err := configexport.SkillsRepo(ctx, settings(`{"skills_repo": 42}`), "/srv/x/skills/skills.git"); err == nil {
		t.Errorf("a skills_repo that is not a string names %q instead of stopping the export (config.Get's rule)", r)
	}
	if !slices.Contains(configexport.KnownSettings, "skills_repo") {
		t.Error("skills_repo is not a setting the export knows: an export with it set would stop")
	}

	script, _ := filepath.Abs("../../ops/skills/skills.sh")
	origin := &skills.Store{Script: script, Repo: filepath.Join(t.TempDir(), "skills.git"), Export: t.TempDir()}
	seedDir := t.TempDir()
	if out, err := exec.Command("bash", "-c", "mkdir -p "+seedDir+"/alpha && printf -- '---\\ndescription: a\\n---\\n' > "+seedDir+"/alpha/SKILL.md").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	c, err := origin.Seed(ctx, seedDir)
	if err != nil {
		t.Fatal(err)
	}
	fresh := func() *skills.Store {
		return &skills.Store{Script: script, Repo: filepath.Join(t.TempDir(), "skills.git"), Export: t.TempDir()}
	}
	ref := func(repo string) []byte { b, _ := configexport.Skills(repo, c); return b }

	st := fresh()
	msg, err := skills.RestoreRef(ctx, st, ref(origin.Repo))
	if err != nil || !strings.Contains(msg, "skills were not restored") {
		t.Errorf("a reference to a box's own directory: %q %v", msg, err)
	}
	if h, _ := st.Head(ctx); h != "" {
		t.Errorf("skills appeared from a local reference: %s", h)
	}
	if msg, err := skills.RestoreRef(ctx, nil, ref("file://"+origin.Repo)); err != nil || !strings.Contains(msg, "skills were not restored") {
		t.Errorf("no skills directory on this box: %q %v", msg, err)
	}
	msg, err = skills.RestoreRef(ctx, st, ref("file://"+origin.Repo))
	if err != nil || !strings.Contains(msg, c) {
		t.Fatalf("restore from the named repository: %q %v", msg, err)
	}
	if h, _ := st.Head(ctx); h != c {
		t.Errorf("main after the restore is %q, not %s", h, c)
	}
	// a repository this box cannot clone (R42 D): said in words, with the reason, and the import goes on; nothing appears
	gone := fresh()
	if msg, err := skills.RestoreRef(ctx, gone, ref("file://"+filepath.Join(t.TempDir(), "gone.git"))); err != nil || !strings.Contains(msg, "skills were NOT restored") || !strings.Contains(msg, "could not be cloned") {
		t.Errorf("a repository that cannot be cloned must be said in words, with why, and not fail the import: %q %v", msg, err)
	}
	if h, _ := gone.Head(ctx); h != "" {
		t.Errorf("skills appeared from a failed clone: %s", h)
	}
}

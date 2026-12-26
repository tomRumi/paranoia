package configexport_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/domain/config"
)

// config-backend: an export into a directory removes the files it owns that are no longer in the configuration (and the directories that leaves empty), and nothing else: not a file of another shape in its directories (a project's proof files), not a directory it does not write.
func TestConfigBackendWriteRemovesOnlyItsOwnStaleFiles(t *testing.T) {
	dir := t.TempDir()
	put := func(rel, s string) {
		p := filepath.Join(dir, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range []string{"README.md", ".git/config", "agents/notes.txt", "agents/gone.json", "projects/old/settings.json", "rules.json", "projects/demo/proof/questions.json", "connectors/site/manifest.json"} {
		put(rel, "x")
	}
	n, err := configexport.Write(dir, map[string][]byte{"agents/engineer.json": []byte("{}\n")})
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("removed %d stale files, want 3 (agents/gone.json, projects/old/settings.json, rules.json)", n)
	}
	for rel, want := range map[string]bool{"README.md": true, ".git/config": true, "agents/notes.txt": true, "agents/engineer.json": true, "projects/demo/proof/questions.json": true, "connectors/site/manifest.json": true,
		"agents/gone.json": false, "projects/old/settings.json": false, "projects/old": false, "rules.json": false} {
		if _, err := os.Stat(filepath.Join(dir, rel)); (err == nil) != want {
			t.Errorf("%s: there = %v, want %v", rel, err == nil, want)
		}
	}
}

// config-backend: every setting the installer writes once into AO (R9: ops/install.sh, $ETC/bootstrap/settings.json, imported by `ao config import`) is one the export knows, or the
// first export of an installed box stops at it (seen on the box: backup_max_age_hours).
func TestConfigBackendKnowsTheInstallersSettings(t *testing.T) {
	raw, err := os.ReadFile("../../ops/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	var prog string
	for _, ln := range strings.Split(string(raw), "\n") {
		if strings.Contains(ln, "bootstrap/settings.json.new") && strings.HasPrefix(ln, "jq ") {
			if m := regexp.MustCompile(`'([^']*)'`).FindStringSubmatch(ln); m != nil {
				prog = m[1]
			}
		}
	}
	keys := regexp.MustCompile(`\b([a-z][a-z0-9_]*):`).FindAllStringSubmatch(prog, -1)
	if len(keys) == 0 {
		t.Fatal("no bootstrap settings found in ops/install.sh (the line that writes $ETC/bootstrap/settings.json.new with jq)")
	}
	for _, k := range keys {
		if !slices.Contains(configexport.KnownSettings, k[1]) {
			t.Errorf("ops/install.sh writes the setting %s, which configexport.KnownSettings does not know: the export of an installed box would stop at it", k[1])
		}
	}
}

// config-backend: every setting declared as a config.Key (pkg/domain/config, where the settings are declared) is one the export knows (KnownSettings) or names as this box's
// state (Runtime). Otherwise the export stops at it as soon as a page saves it (seen: screen_*, deputy_may_*, a source project). Read from the source, so a new key is caught the
// day it is declared. Only that directory is read: a test that names a whole tree reads it for the CI selector (ci/features), and every change there would select this package.
func TestConfigBackendKnowsEveryConfigKey(t *testing.T) {
	lit := regexp.MustCompile(`\bKey\[[^\]]*\]\{Name:\s*"([a-z0-9_]+)"`)
	files, err := filepath.Glob(filepath.Join("../../pkg/domain/config", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	for _, p := range files {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range lit.FindAllStringSubmatch(string(src), -1) {
			found[m[1]] = p
		}
	}
	if len(found) < 20 {
		t.Fatalf("found %d config keys, which is too few: the scan is broken", len(found))
	}
	for k, p := range found {
		if !slices.Contains(configexport.KnownSettings, k) && !slices.Contains(configexport.Runtime, k) {
			t.Errorf("%s declares the setting %s, which is neither in configexport.KnownSettings (configuration) nor in configexport.Runtime (this box's state)", p, k)
		}
	}
}

// The switches after research are named from the delegation classes (config.AfterResearchSwitches), which the source scan above cannot read: every one is a setting the export knows.
func TestConfigBackendKnowsTheSwitchesAfterResearch(t *testing.T) {
	for _, s := range config.AfterResearchSwitches {
		if !slices.Contains(configexport.KnownSettings, s.Key.Name) {
			t.Errorf("the switch %s is not in configexport.KnownSettings: the export would stop at it once the owner saves it", s.Key.Name)
		}
	}
}

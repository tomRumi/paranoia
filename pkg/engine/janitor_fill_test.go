package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// fillInventory lists containers with the launcher's own Inventory; everything else is the fake.
type fillInventory struct {
	*fakes.Launcher
	step *launcher.Step
}

func (f fillInventory) Inventory(ctx context.Context) ([]contract.ContainerInfo, error) {
	return f.step.Inventory(ctx)
}

// A cache fill has no run row and works for minutes: the janitor must not take it for a lost run.
func TestTheJanitorLeavesACacheFillAlone(t *testing.T) {
	dbtest.Parallel(t)
	ctx := context.Background()
	argv := (&launcher.Walls{}).FillArgs(launcher.FillSpec{ID: 7, Instance: "prod", Image: "img", Command: "make", Folders: []string{"/state/other/cache"}, Timeout: 30 * time.Minute}, "none")
	labels, name := map[string]string{}, ""
	for i, a := range argv {
		switch a {
		case "--label":
			k, v, _ := strings.Cut(argv[i+1], "=")
			labels[k] = v
		case "--name":
			name = argv[i+1]
		}
	}
	var has []string
	for k, v := range labels {
		has = append(has, k+"="+v)
	}
	// a podman that has this one container and filters by label as podman does
	dir := t.TempDir()
	row, err := json.Marshal([]map[string]any{{"Names": []string{name}, "Labels": labels, "State": "running", "Created": time.Now().Add(-5 * time.Minute).Unix()}})
	if err != nil {
		t.Fatal(err)
	}
	pod := filepath.Join(dir, "podman")
	script := "#!/bin/sh\nf=$(echo \"$*\" | sed -n 's/.*label=\\([^ ]*\\).*/\\1/p')\ncase \" " + strings.Join(has, " ") + " \" in *\" $f\"[=\\ ]*) cat " + dir + "/ps.json;; *) echo '[]';; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "ps.json"), row, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pod, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	en, err := New(pool, Deps{Launcher: fillInventory{fakes.New(), &launcher.Step{Podman: pod, Instance: "prod"}}, Notify: store.Notifier{}}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	acts, err := en.Janitor(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(acts, func(a Action) bool { return a.Container == name }); i >= 0 {
		t.Fatalf("the janitor would end the running fill: %+v", acts[i])
	}
}

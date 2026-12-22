package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/graph"
)

// Binding a publish workflow to a project asks the project's connector what it offers (pkg/engine/move.go place -> graph.Bind). Here the manifest is the REAL one, from the fake
// connector run by the runner, in each mode: a connector without effect_check cannot be bound to a workflow that publishes, and the refusal says why (design 4.6, M6.1).
func TestAPublishWorkflowCannotBindToAConnectorWithoutEffectCheck(t *testing.T) {
	b, err := os.ReadFile("../../seed/graphs/software-full.json")
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.ReadFile("../../seed/connectors/fake/connector")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	os.Chmod(root, 0o755)
	os.MkdirAll(filepath.Join(root, "p"), 0o755)
	os.WriteFile(filepath.Join(root, "p", "connector"), exe, 0o755)
	r := &connector.Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}
	bind := func(cfg map[string]any) []string {
		out, err := r.Run(context.Background(), "p", "p", "manifest", nil, cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		var m connector.Manifest
		json.Unmarshal(out, &m)
		return graph.Bind(g, graph.Project{HasEnv: true, ServerSlots: map[string]bool{"target": true, "playwright": true},
			HasConnector: true, ConnectorVerbs: m.Verbs, PublishIsNoop: m.PublishIsNoop})
	}
	if errs := bind(map[string]any{"mode": "idempotent"}); len(errs) != 0 {
		t.Fatalf("control: the fake with effect_check does not bind: %v", errs)
	}
	if errs := bind(map[string]any{"mode": "no_effect_check"}); !strings.Contains(strings.Join(errs, "\n"), "must offer effect_check, or publish cannot be bound") {
		t.Errorf("a connector without effect_check was bound or refused without the reason: %v", errs)
	}
	if errs := bind(map[string]any{"publish_is_noop": true}); !strings.Contains(strings.Join(errs, "\n"), "publish_is_noop") {
		t.Errorf("a no-op publish was bound without the owner's OK: %v", errs)
	}
}

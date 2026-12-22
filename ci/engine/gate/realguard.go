package gate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"agent_orchestrator/pkg/connector"
)

// realGuard is the engine's connector the way production has it: the seed's own fake connector run by pkg/connector's Runner, so every verb goes through the guard (the health look
// around a writing verb, the comparison, the words). The unguarded engine fake (pkg/engine/fakes) plays a connector only; it cannot show what the guard does to a publish's answer.
type realGuard struct {
	r      *connector.Runner
	config map[string]any
}

func newRealGuard(t testing.TB, config map[string]any) *realGuard {
	t.Helper()
	root := t.TempDir()
	os.Chmod(root, 0o755)
	dir := filepath.Join(root, Project)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../../../seed/connectors/fake/connector")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "connector"), b, 0o755); err != nil {
		t.Fatal(err)
	}
	return &realGuard{r: &connector.Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}, config: config}
}

func (g *realGuard) Call(ctx context.Context, project, verb string, in any) ([]byte, error) {
	return g.r.Run(ctx, project, project, verb, in, g.config, nil)
}

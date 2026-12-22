package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/connector"
)

// Slice-end step 7 asks the product's own health path and shows what came back in the words it came with. Here the answers are the REAL runner's, from the fake connector in each mode
// (the broker's Admin.runVerb calls the same Runner.Run): a connector that answers non-JSON or fails shows its own words and is red; a healthy one is green with its points; a project the
// instance does not hold is said in words and is not an error.
func TestConnectorHealthLineSaysWhatTheConnectorSaid(t *testing.T) {
	exe, err := os.ReadFile("../../seed/connectors/fake/connector")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	os.Chmod(root, 0o755)
	os.MkdirAll(filepath.Join(root, "p"), 0o755)
	os.WriteFile(filepath.Join(root, "p", "connector"), exe, 0o755)
	r := &connector.Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}
	with := func(cfg map[string]any) func(context.Context, string, string, any) ([]byte, error) {
		return func(ctx context.Context, project, verb string, in any) ([]byte, error) {
			return r.Run(ctx, "p", "p", verb, in, cfg, nil)
		}
	}
	refuse := func(status int, body string) func(context.Context, string, string, any) ([]byte, error) {
		return func(context.Context, string, string, any) ([]byte, error) {
			return nil, &broker.AdminError{Status: status, Path: "/connector/x/health", Body: body}
		}
	}
	for _, c := range []struct {
		name string
		call func(context.Context, string, string, any) ([]byte, error)
		ok   bool
		want []string
	}{
		{"healthy", with(map[string]any{}), true, []string{"health OK (2 points, 0 bad)"}},
		{"broken target", with(map[string]any{"health": "broken"}), false, []string{"health RED", "the target does not work (health mode broken)", "(2 points, 1 bad)"}},
		{"not json", with(map[string]any{"fault": "health:garbage"}), false, []string{"health RED", "this is not json"}},
		{"connector fails with words", with(map[string]any{"fault": "health:exit"}), false, []string{"health RED", "the fake connector was told to fail"}},
		{"connector refuses at the broker (secrets not given)", refuse(http.StatusBadGateway, "the secrets SITE_USER and SITE_PASS were not given"), false, []string{"health RED", "the secrets SITE_USER and SITE_PASS were not given"}},
		{"project on no instance", refuse(http.StatusNotFound, `no project "x"`), true, []string{"not on this instance", "owner's config only"}},
		{"project without a connector", refuse(http.StatusConflict, "the project x has no connector"), true, []string{"has no connector"}},
	} {
		line, ok := connectorHealthLine(context.Background(), c.call, "x")
		if ok != c.ok {
			t.Errorf("%s: ok=%v, want %v: %s", c.name, ok, c.ok, line)
		}
		for _, w := range c.want {
			if !strings.Contains(line, w) {
				t.Errorf("%s: the line lacks %q: %s", c.name, w, line)
			}
		}
		if strings.Contains(line, "Expecting value") || strings.Contains(line, "unreadable") {
			t.Errorf("%s: the connector's words were replaced: %s", c.name, line)
		}
	}
}

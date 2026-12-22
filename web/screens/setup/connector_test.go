package setup

import (
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
)

// The rules a save is held to are tested where they live (pkg/domain/projects, pkg/service/projects); this is the page's own: the default is shown as a placeholder, never copied.
func TestCfgFieldsShowTheDefaultAsAPlaceholder(t *testing.T) {
	wpLike := domain.InstalledConnector{Name: "wp-like", ConfigKeys: []string{"site_url", "volatile_patterns"}, ConfigDefaults: map[string]any{"volatile_patterns": []any{"nonce=[a-f0-9]+"}}}
	f := cfgFields(wpLike, map[string]any{})
	if len(f) != 3 || f[1].Default != `["nonce=[a-f0-9]+"]` || f[1].Value != "" || f[2].Key != "timeout_seconds" {
		t.Errorf("fields: %+v", f)
	}
	if f := cfgFields(wpLike, map[string]any{"site_url": "https://x.example.test"}); f[0].Value != "https://x.example.test" {
		t.Errorf("the owner's value: %+v", f)
	}
}

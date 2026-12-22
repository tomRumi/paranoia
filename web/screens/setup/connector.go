package setup

// A project's connector on its settings page (design 4.6): the fields the page shows. The page only PICKS one of the connectors installed on the broker (root's
// ops/install-connectors.sh; the GUI never installs, uploads or edits code) and edits that connector's config: the keys its manifest declares, the timeout, and the NAMES of the
// secrets it is handed. The rules a save is held to (the fence on a value, the secrets of this project only) are in pkg/domain/projects and pkg/service/projects.

import (
	"agent_orchestrator/pkg/connlimit"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/projects"
)

// cfgField is one config key as the page shows it: the owner's value (empty: none, the connector's default applies) and the connector's default.
type cfgField struct{ Key, Value, Default string }

// cfgFields lists the keys the owner may set for a connector: the manifest's declared ones, then the timeout every connector has (pkg/connlimit).
func cfgFields(e domain.InstalledConnector, cfg map[string]any) []cfgField {
	keys := append(append([]string{}, e.ConfigKeys...), connlimit.Key)
	var out []cfgField
	for _, k := range keys {
		f := cfgField{Key: k}
		if v, ok := cfg[k]; ok {
			f.Value = projects.Show(v)
		}
		if d, ok := e.ConfigDefaults[k]; ok {
			f.Default = projects.Show(d)
		}
		out = append(out, f)
	}
	return out
}

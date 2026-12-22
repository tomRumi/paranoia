package integrations

// InstalledConnector is one connector installed on the broker as a project's Settings page offers it (design 4.6): its name, its verbs, the config keys it reads and its own
// defaults for them, whether it is a model provider module (which serves no project, design M3 §4.1), and why its manifest could not be read ("" = it answered).
// pkg/wfbind Installed makes it from the broker's listing, so a screen reads the listing without the connector package.
type InstalledConnector struct {
	Name           string
	Verbs          []string
	ConfigKeys     []string
	ConfigDefaults map[string]any
	PublishIsNoop  bool
	Provider       bool
	Err            string
}

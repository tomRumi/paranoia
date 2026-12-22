// Package kinds is the table of evidence kinds a project's proof declaration may name. It imports nothing, so the projects service and its domain can check a kind
// without reaching pkg/proof's evidence and visitor code (and through them the database); pkg/proof reads the same table.
package kinds

// Known lists every kind the declaration may name, and whether its rule is built.
var Known = map[string]bool{"web": true, "files": true, "cli": false, "library": false, "api": false}

// Built lists the kinds whose rule is built, in the order the settings screen offers them.
func Built() []string { return []string{"web", "files"} }

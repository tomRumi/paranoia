// Package seed embeds the release's system.json, so the record step knows the system environment's image before the deploy has copied the seed directory into place.
package seed

import _ "embed"

//go:embed system.json
var System []byte

// Package connlimit is the one place that says how long a call to a project's connector may take (design 4.6, "Connector contract": the broker runs it "with a timeout"). The number is
// the project's own, `timeout_seconds` in projects.connector_config (a number of seconds, fractions allowed), so it is set per connector, beside the connector's other settings, and
// every layer derives its bound from it: the broker kills the connector at the limit (pkg/connector), the admin client waits as long as its caller's context allows (pkg/broker),
// and the engine's bound for the call is the limit of each call it makes plus one TxTimeout for the answer to travel and be recorded (pkg/engine). A project that names none gets Default.
// Imports nothing, so both the engine and the connector runner can read it.
package connlimit

import (
	"encoding/json"
	"time"
)

// Key is the connector_config field that holds the limit, in seconds.
const Key = "timeout_seconds"

// Default is the limit of a connector call whose project names none.
const Default = time.Minute

// Of reads the limit from a project's connector_config (nil, absent, zero or not a number: Default).
func Of(cfg map[string]any) time.Duration {
	var s float64
	switch v := cfg[Key].(type) {
	case float64:
		s = v
	case int:
		s = float64(v)
	case json.Number:
		s, _ = v.Float64()
	}
	if s <= 0 {
		return Default
	}
	return time.Duration(s * float64(time.Second))
}

// OfJSON reads the limit from the stored connector_config (invalid or empty JSON: Default).
func OfJSON(raw []byte) time.Duration {
	var cfg map[string]any
	_ = json.Unmarshal(raw, &cfg)
	return Of(cfg)
}

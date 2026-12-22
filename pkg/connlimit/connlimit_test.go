package connlimit

import (
	"testing"
	"time"
)

func TestTheLimitIsTheProjectsOwnOrTheDefault(t *testing.T) {
	for raw, want := range map[string]time.Duration{
		`{"timeout_seconds":300}`: 300 * time.Second,
		`{"timeout_seconds":0.5}`: 500 * time.Millisecond,
		`{}`:                      Default,
		``:                        Default,
		`{"timeout_seconds":0}`:   Default,
		`{"timeout_seconds":"9"}`: Default,
		`not json`:                Default,
	} {
		if got := OfJSON([]byte(raw)); got != want {
			t.Errorf("%q: %v, want %v", raw, got, want)
		}
	}
}

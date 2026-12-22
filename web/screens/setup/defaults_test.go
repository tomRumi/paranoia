package setup_test

import (
	"net/url"
	"strings"
	"testing"
)

// The Common rules and an agent's Instructions say, above the form, that the seed's text is a default and not the app; saving one's own version takes the note away.
func TestDefaultTextIsSaidSoUntilTheOwnerSavesOwn(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	const note = "default text that ships with Paranoia"
	for _, p := range []string{"/agents/common", "/agents/engineer/instructions"} {
		if _, body := s.get(boss, p); !strings.Contains(body, note) {
			t.Errorf("%s: the seed's text carries no default note", p)
		}
	}
	if _, body := s.get(boss, "/agents/common"); !strings.Contains(body, "counts as failed") {
		t.Error("the Common rules do not say agents must still be told to finish with submit_result")
	}
	s.post(boss, "/agents/common", url.Values{"instructions": {"Be brief. Finish with submit_result."}})
	s.post(boss, "/agents/engineer/instructions", url.Values{"instructions": {"Do the work. Call submit_result when done."}})
	for _, p := range []string{"/agents/common", "/agents/engineer/instructions"} {
		if _, body := s.get(boss, p); strings.Contains(body, note) {
			t.Errorf("%s: the owner's own version still says it is a default", p)
		}
	}
	if _, body := s.get(boss, "/agents"); !strings.Contains(body, "are defaults, not part of the app") {
		t.Error("the Agents page does not say the agents are defaults")
	}
}

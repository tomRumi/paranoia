package settings_test

import (
	"context"
	"strings"
	"testing"
)

func TestScreenSettings(t *testing.T) {
	s, st := setup()
	st.AddBearerProvider("openrouter")
	ctx := context.Background()

	p, err := s.Screen(ctx)
	if err != nil || p.Backend != "clef" || p.Threshold != 0.5 || p.Provider != "" || len(p.Providers) != 1 || p.Providers[0] != "openrouter" {
		t.Fatalf("defaults: clef, 0.5, no provider chosen, the keyed providers offered: %+v %v", p, err)
	}
	refused(t, s.SaveScreen(ctx, owner, "prompt-guard", "0.5", "openrouter"), 422, "prompt-guard")
	refused(t, s.SaveScreen(ctx, owner, "clef", "0", "openrouter"), 422, "threshold")
	refused(t, s.SaveScreen(ctx, owner, "clef", "1.5", "openrouter"), 422, "threshold")
	refused(t, s.SaveScreen(ctx, owner, "clef", "abc", "openrouter"), 422, "threshold")
	refused(t, s.SaveScreen(ctx, owner, "clef", "0.5", "no-such"), 422, "no-such")
	refused(t, s.SaveScreen(ctx, owner, "clef", "0.5", ""), 422, "provider")
	untouched(t, st, "screen_backend")
	if err := s.SaveScreen(ctx, 0, "clef", "0.5", "openrouter"); err == nil {
		t.Fatal("a save with no actor was accepted")
	}
	if err := s.SaveScreen(ctx, owner, "clef", "0.35", "openrouter"); err != nil {
		t.Fatal(err)
	}
	if st.Row("screen_backend") != `"clef"` || st.Row("screen_threshold") != `0.35` || st.Row("screen_provider") != `"openrouter"` || st.UpdatedBy("screen_threshold") != int64(owner) {
		t.Fatalf("rows %s %s %s", st.Row("screen_backend"), st.Row("screen_threshold"), st.Row("screen_provider"))
	}
	if h := st.History(); len(h) != 1 || h[0].Action != "settings.screen" || !strings.Contains(h[0].Summary, "0.35") {
		t.Fatalf("history: %+v", h)
	}
	// "none" is allowed and needs no provider; the page says what it means
	if err := s.SaveScreen(ctx, owner, "none", "0.35", ""); err != nil || st.Row("screen_backend") != `"none"` {
		t.Fatalf("none: %v", err)
	}
	if p, _ := s.Screen(ctx); p.Backend != "none" || p.Provider != "openrouter" {
		t.Fatalf("after none: %+v", p)
	}
	// the history says what is stored: the provider kept, not the empty field of the form
	if h := st.History(); len(h) != 2 || !strings.Contains(h[1].Summary, "provider openrouter") {
		t.Fatalf("history after none: %+v", h)
	}
}

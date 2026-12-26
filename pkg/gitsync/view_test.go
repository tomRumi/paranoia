package gitsync

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// PAR-221: the code a run with no card reads. The real script runs (podman is the stand-in of lock_test.go) against a code host over http.

func shown(t *testing.T, work string) string {
	t.Helper()
	return git(t, work, "rev-parse", "HEAD")
}

func TestLookShowsTheHostsBaseBranchAsItIsNow(t *testing.T) {
	s, h := locked(t)
	host := h.add(t, "demo")
	git(t, host, "update-ref", "refs/heads/trunk", "main") // a base branch not called main
	s.Remote = func(context.Context, string) (Remote, bool, error) {
		return Remote{URL: h.url + "/demo.git", Token: "secret", Base: "trunk"}, true, nil
	}
	ctx, work := context.Background(), t.TempDir()
	for _, m := range []string{"one", "two"} { // a commit between two turns
		want := commit(t, host, "trunk", m)
		got, stale, err := s.Look(ctx, ctx, "demo", work, 30*time.Second)
		if err != nil || stale != nil || got != want || shown(t, work) != want {
			t.Fatalf("%s: %q, stale %v, %v; want %s", m, got, stale, err, want)
		}
	}
}

func TestLookDoesNotWaitForAHangingHost(t *testing.T) {
	s, h := locked(t)
	host := h.add(t, "demo")
	life, stop := context.WithCancel(context.Background())
	defer stop()
	ctx, work := context.Background(), t.TempDir()
	h.hang.Store(true)
	start := time.Now()
	if got, _, err := s.Look(ctx, life, "demo", work, time.Second); err == nil || got != "" {
		t.Fatalf("with no copy at all and a silent host: %q %v", got, err)
	}
	<-h.hung
	asks := h.asks.Load()
	if _, _, err := s.Look(ctx, life, "demo", work, time.Second); err == nil || h.asks.Load() != asks {
		t.Fatalf("a second turn asked the host again (%d, then %d): %v", asks, h.asks.Load(), err)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Fatalf("two turns took %s", d)
	}
	h.hang.Store(false)
	if err := pull(within(t, 20*time.Second), s, "demo", "C-1"); err != nil { // a card's run does not wait for the view's fetch
		t.Fatalf("a card's pull during a hanging fetch: %v", err)
	}
	stop() // the app ends: so does the fetch
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		s.mu.Lock()
		n := len(s.fetching)
		s.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the fetch outlived the app")
		}
	}
	if e, err := os.ReadDir(work); err != nil || len(e) != 0 {
		t.Fatalf("a fetch nobody waited for wrote into /work: %v %v", e, err)
	}
	// the newer of the two copies: the project's own repository on the box, which the card's pull brought
	want := git(t, host, "rev-parse", "main")
	h.hang.Store(true)
	again, stopAgain := context.WithCancel(ctx)
	defer stopAgain()
	got, stale, err := s.Look(ctx, again, "demo", work, time.Second)
	if err != nil || stale == nil || got != want {
		t.Fatalf("the fallback: %q, stale %v, %v; want %s", got, stale, err, want)
	}
}

func TestLookFallsBackToTheNewerCopy(t *testing.T) {
	s, h := locked(t)
	host := h.add(t, "demo")
	ctx, work := context.Background(), t.TempDir()
	if _, _, err := s.Look(ctx, ctx, "demo", work, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	box := filepath.Join(s.Dir, "demo.git")
	git(t, s.Dir, "clone", "-q", "--bare", host, box)
	t.Setenv("GIT_COMMITTER_DATE", "2039-01-01T00:00:00Z")
	want := commit(t, box, "main", "the box's own, newer")
	s.Remote = func(context.Context, string) (Remote, bool, error) {
		return Remote{URL: h.url + "/gone.git", Token: "secret"}, true, nil
	}
	got, stale, err := s.Look(ctx, ctx, "demo", work, 30*time.Second)
	if err != nil || stale == nil || got != want {
		t.Fatalf("%q, stale %v, %v; want %s", got, stale, err, want)
	}
}

func TestLookAtAProjectWithNoRepository(t *testing.T) {
	s, _ := locked(t)
	s.Remote = nil
	ctx := context.Background()
	if got, stale, err := s.Look(ctx, ctx, "demo", t.TempDir(), time.Second); got != "" || stale != nil || err != nil {
		t.Fatalf("%q %v %v", got, stale, err)
	}
}

package ops

import (
	"context"
	"strings"
	"testing"
	"time"
)

// PAR-187 A6: many cards waiting for one provider make one notice; the phone hears only of a wait longer than an hour.
func TestOneNoticePerHeldProvider(t *testing.T) {
	ctx := context.Background()
	s := Store{DB: newDB(t, "")}
	must(t, errOf(s.DB.Exec(ctx, `INSERT INTO ao.providers(name,wire,base_url,auth) VALUES ('claude','openai','https://x.example/v1','none')`)))
	p := ProviderLimits{Store: s}
	now := time.Now()
	once := func() {
		t.Helper()
		if err := p.Once(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	row := func() (n int, text string, due bool) {
		t.Helper()
		if err := s.DB.QueryRow(ctx, `SELECT count(*), coalesce(max(text),''), coalesce(bool_or(next_try_at<=now()),false) FROM ao.alerts WHERE cause='provider_limit' AND resolved_at IS NULL`).Scan(&n, &text, &due); err != nil {
			t.Fatal(err)
		}
		return
	}
	set := func(until time.Duration) {
		t.Helper()
		if _, err := s.DB.Exec(ctx, `UPDATE ao.providers SET hold_since=$1, hold_until=$2, hold_kind='session limit', hold_timed=true WHERE name='claude'`, now, now.Add(until)); err != nil {
			t.Fatal(err)
		}
	}
	set(30 * time.Minute)
	once()
	once()
	if n, text, due := row(); n != 1 || due || !strings.Contains(text, "the session limit is reached, goes on at") {
		t.Fatalf("a short wait: %d %q due %v", n, text, due)
	}
	set(3 * time.Hour) // a longer limit during the hold
	once()
	if n, _, due := row(); n != 1 || !due {
		t.Fatalf("a long wait: %d, due %v", n, due)
	}
	now = now.Add(4 * time.Hour)
	once()
	if n, _, _ := row(); n != 0 {
		t.Fatalf("the time passed and the notice is still open: %d", n)
	}
}

func errOf(_ any, err error) error { return err }

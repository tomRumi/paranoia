package ops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// PAR-245 A5: notes that waited more than five minutes for the screen make one alert, with the reason and their number, and it closes when they are screened.
func TestOneNoticeWhileNotesWaitForTheScreen(t *testing.T) {
	ctx := context.Background()
	s := Store{DB: newDB(t, "")}
	exec := func(sql string, a ...any) {
		t.Helper()
		if _, err := s.DB.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	now := time.Now()
	note := func(age time.Duration, waiting string) {
		// the chat and the run of a note do not matter here: no foreign keys for the insert
		must(t, pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role=replica`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO ao.proposals(chat_id, run_id, source, name, tool, args, kind, status, waiting, created_at) VALUES (1,1,'toolserver','agent_memory','learn','{}','note','queued',$1,$2)`, waiting, now.Add(-age))
			return err
		}))
	}
	w := ScreenWaits{Store: s}
	once := func() {
		t.Helper()
		if err := w.Once(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	row := func() (n int, text string) {
		t.Helper()
		if err := s.DB.QueryRow(ctx, `SELECT count(*), coalesce(max(text),'') FROM ao.alerts WHERE cause='note_screen' AND resolved_at IS NULL`).Scan(&n, &text); err != nil {
			t.Fatal(err)
		}
		return
	}
	note(time.Minute, "the scorer answered HTTP 500")
	once()
	if n, text := row(); n != 0 {
		t.Fatalf("a short wait: %q", text)
	}
	note(6*time.Minute, "the scorer answered HTTP 500")
	for range 20 {
		once()
	}
	if n, text := row(); n != 1 || !strings.HasPrefix(text, "1 memory note has waited more than 5 minutes for the screen: the scorer answered HTTP 500.") {
		t.Fatalf("%d %q", n, text)
	}
	note(7*time.Minute, "")
	exec(`UPDATE ao.proposals SET waiting='the scorer answered HTTP 401' WHERE waiting<>''`)
	once()
	if n, text := row(); n != 1 || !strings.HasPrefix(text, "2 memory notes have waited more than 5 minutes for the screen: the scorer answered HTTP 401.") {
		t.Fatalf("%d %q", n, text)
	}
	if got := q(t, s.DB, `SELECT count(*) FROM ao.messages`) + " " + q(t, s.DB, `SELECT count(*) FROM ao.alerts`); got != "0 1" {
		t.Errorf("chat lines and alerts: %s", got)
	}
	exec(`UPDATE ao.proposals SET waiting='no scoring provider is chosen: the owner has to choose one or switch the screen off (Settings, Deputy-owner)' WHERE waiting<>''`)
	once()
	if _, text := row(); strings.Count(text, "Settings, Deputy-owner") != 1 || !strings.Contains(text, "the owner has to choose one or switch the screen off") {
		t.Fatalf("%q", text)
	}
	exec(`UPDATE ao.proposals SET screen='clean', waiting=''`)
	once()
	if n, text := row(); n != 0 {
		t.Errorf("screened and still open: %q", text)
	}
}

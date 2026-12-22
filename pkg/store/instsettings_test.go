package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	dom "agent_orchestrator/pkg/domain/settings"
	svc "agent_orchestrator/pkg/service/settings"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The instance settings service on Postgres: the rows it writes keep the encodings the engine and the broker read, one history row says who and what, and a refusal or a failed unit
// writes nothing (the same cases the memfake runs).
func TestInstanceSettingsOnPostgres(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	owner := dbtest.User(t, ctx, pool, "own", "owner", "x")
	s := &svc.Service{UoW: store.SettingsUnit{DB: pool}, IsGitDir: func(string) bool { return true }}
	by := contract.ActorID(owner)
	row := func(k string) string {
		var v string
		if err := pool.QueryRow(ctx, `SELECT coalesce((SELECT value::text FROM ao.settings WHERE key=$1),'')`, k).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	hist := func() (n int, last string, actor int64) {
		pool.QueryRow(ctx, `SELECT count(*), coalesce(max(summary),''), coalesce(max(actor_id),0) FROM ao.history WHERE action LIKE 'settings.%' OR action IN ('notify.settings.saved','setting.saved')`).Scan(&n, &last, &actor)
		return
	}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ok(s.SetPaused(ctx, by, true))
	if row("paused") != "true" {
		t.Errorf("paused %s", row("paused"))
	}
	ok(s.SaveBuildLimits(ctx, by, dom.BuildLimits{Minutes: 30, Memory: "4G", CPUs: 2, Pids: 100, DiskGiB: 5}))
	ok(s.SaveRunLimits(ctx, by, 45, 12))
	ok(s.SaveLimit(ctx, by, "never_alone", "pay\ndelete"))
	if row("image_build_memory") != `"4g"` || row("image_build_cpus") != "2" || row("no_progress_minutes") != "45" || row("never_alone") != `["pay", "delete"]` {
		t.Errorf("rows %s %s %s %s", row("image_build_memory"), row("image_build_cpus"), row("no_progress_minutes"), row("never_alone"))
	}
	page, err := s.Limits(ctx)
	if err != nil || !page.Paused || page.BuildProblem != "" || page.Build.Pids != 100 || page.NoProgress != 45 || page.Horizon != 12 || page.NoProgressUnreadable {
		t.Errorf("the page reads what was saved: %+v %v", page, err)
	}
	// the never list: a locked read-modify-write of the row seed/base.json plants (dbtest's database is not seeded, so the test plants it; a missing row is refused 503, as before)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.settings(key,value) VALUES ('egress_never_hosts','[]') ON CONFLICT (key) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	ok(s.AddNeverHost(ctx, by, "n1.example.com"))
	ok(s.RemoveNeverHost(ctx, by, "N1.example.com."))
	var r contract.Refusal
	if err := s.RemoveNeverHost(ctx, by, "n1.example.com"); !errors.As(err, &r) || r.Code != 422 {
		t.Errorf("removing an absent host: %v", err)
	}
	// the config repository: set, then cleared (the row goes)
	ok(s.SetConfigRepo(ctx, by, "/srv/cfg"))
	if row("config_repo") != `"/srv/cfg"` {
		t.Errorf("config_repo %s", row("config_repo"))
	}
	ok(s.ClearConfigRepo(ctx, by))
	if row("config_repo") != "" {
		t.Errorf("config_repo not cleared: %s", row("config_repo"))
	}
	// notifications: the user's own topic and the instance rows, with the old and new in one history row
	ok(s.SaveNotifications(ctx, by, dom.Notifications{Topic: "t1", URL: "https://ntfy.sh", CIStaleHours: "12"}))
	ok(s.SaveNotifications(ctx, by, dom.Notifications{Topic: "t2"}))
	var topic string
	pool.QueryRow(ctx, `SELECT coalesce(ntfy_topic,'') FROM ao.users WHERE id=$1`, owner).Scan(&topic)
	var before, after string
	pool.QueryRow(ctx, `SELECT before::text, after::text FROM ao.history WHERE action='notify.settings.saved' ORDER BY id DESC LIMIT 1`).Scan(&before, &after)
	if topic != "t2" || row("ntfy_url") != "" || row("ci_stale_hours") != "" || !strings.Contains(before, "https://ntfy.sh") || !strings.Contains(after, "t2") {
		t.Errorf("topic %s url %q before %s after %s", topic, row("ntfy_url"), before, after)
	}
	ok(s.SaveNotifications(ctx, by, dom.Notifications{Topic: "t3", URL: "https://ntfy.sh", CIStaleHours: "12", SlowFactor: "3"}))
	if row("ntfy_url") != `"https://ntfy.sh"` || row("card_slow_factor") != `"3"` {
		t.Errorf("ntfy_url %s slow %s", row("ntfy_url"), row("card_slow_factor"))
	}
	ok(s.SetUnattendedOAuth(ctx, by, true))
	if row("allow_unattended_oauth") != "true" {
		t.Errorf("deputy %s", row("allow_unattended_oauth"))
	}
	n, last, actor := hist()
	if actor != owner || last == "" || n < 10 {
		t.Errorf("history: %d rows, last %q, actor %d", n, last, actor)
	}
	// a refusal and a failed unit write nothing
	n0, _, _ := hist()
	if err := s.SaveLimit(ctx, by, "", "5"); !errors.As(err, &r) || r.Code != 400 {
		t.Errorf("an empty key: %v", err)
	}
	if err := s.SaveNotifications(ctx, by, dom.Notifications{Topic: "bad topic"}); err == nil {
		t.Error("a bad topic was saved")
	}
	if err := s.SaveNotifications(ctx, contract.ActorID(999999), dom.Notifications{Topic: "x"}); !errors.As(err, &r) || r.Code != 404 {
		t.Errorf("an unknown user: %v", err)
	}
	if n1, _, _ := hist(); n1 != n0 || row("ntfy_url") != `"https://ntfy.sh"` {
		t.Errorf("a refusal wrote: %d -> %d", n0, n1)
	}
	u := store.SettingsUnit{DB: pool}
	if err := u.Read().Settings().Put(ctx, "x", []byte("1"), owner); !errors.Is(err, integrations.ErrReadOnly) {
		t.Errorf("a write through Read: %v", err)
	}
	err = u.Do(ctx, func(ctx context.Context, r dom.Repos) error {
		if err := r.Settings().Put(ctx, "paused", []byte("false"), owner); err != nil {
			return err
		}
		return errors.New("stop")
	})
	if err == nil || row("paused") != "true" {
		t.Errorf("a failed unit kept its write: %v %s", err, row("paused"))
	}
}

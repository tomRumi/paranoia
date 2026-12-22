package settings_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	dom "agent_orchestrator/pkg/domain/settings"
	svc "agent_orchestrator/pkg/service/settings"
	"agent_orchestrator/pkg/service/settings/memfake"
)

const owner contract.ActorID = 7

func setup() (*svc.Service, *memfake.Store) {
	st := memfake.New()
	st.AddUser(int64(owner), "old-topic")
	st.Set("egress_never_hosts", `["a.example.com"]`)
	return &svc.Service{UoW: st, IsGitDir: func(p string) bool { return p == "/srv/cfg" }}, st
}

func refused(t *testing.T, err error, code int, want string) {
	t.Helper()
	var r contract.Refusal
	if !errors.As(err, &r) || r.Code != code || !strings.Contains(r.Text, want) {
		t.Fatalf("want a %d refusal with %q, got %v", code, want, err)
	}
}

func untouched(t *testing.T, st *memfake.Store, row string) {
	t.Helper()
	if h := st.History(); len(h) != 0 {
		t.Errorf("a refused save left history: %+v", h)
	}
	if row != "" && st.Row(row) != "" {
		t.Errorf("a refused save wrote %s: %s", row, st.Row(row))
	}
}

func TestEveryWriteNeedsAnActor(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	for name, err := range map[string]error{
		"paused": s.SetPaused(ctx, 0, true), "build": s.SaveBuildLimits(ctx, 0, dom.BuildLimits{}), "run": s.SaveRunLimits(ctx, 0, 1, 1), "limit": s.SaveLimit(ctx, 0, "backoff_minutes", "5"),
		"add": s.AddNeverHost(ctx, 0, "b.com"), "remove": s.RemoveNeverHost(ctx, 0, "a.example.com"), "repo": s.SetConfigRepo(ctx, 0, "/srv/cfg"), "clear": s.ClearConfigRepo(ctx, 0),
		"notify": s.SaveNotifications(ctx, 0, dom.Notifications{}), "deputy": s.SetUnattendedOAuth(ctx, 0, true),
	} {
		var r contract.Refusal
		if !errors.As(err, &r) || r.Code != 400 {
			t.Errorf("%s: want a 400 refusal, got %v", name, err)
		}
	}
	untouched(t, st, "paused")
}

func TestPause(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	if err := s.SetPaused(ctx, owner, true); err != nil {
		t.Fatal(err)
	}
	if st.Row("paused") != "true" || st.UpdatedBy("paused") != int64(owner) {
		t.Errorf("row %q by %d", st.Row("paused"), st.UpdatedBy("paused"))
	}
	s.SetPaused(ctx, owner, false)
	h := st.History()
	if len(h) != 2 || h[0].Action != "settings.paused" || h[0].Summary != "paused the factory: no new container starts" || h[1].Summary != "resumed the factory" || h[1].Actor != int64(owner) {
		t.Errorf("history %+v", h)
	}
}

func TestBuildLimits(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	refused(t, s.SaveBuildLimits(ctx, owner, dom.BuildLimits{Minutes: 999, Memory: "4g", CPUs: 2, Pids: 100, DiskGiB: 5}), 422, "Not saved: build minutes must be 1 to 240, not 999.")
	untouched(t, st, "image_build_minutes")
	// NaN fails no comparison, so a bounds check written as "below or above" lets it through to a row that is not JSON
	refused(t, s.SaveBuildLimits(ctx, owner, dom.BuildLimits{Minutes: 30, Memory: "4g", CPUs: math.NaN(), Pids: 100, DiskGiB: 5}), 422, "Not saved: build cpus must be 0.5 to 16, not NaN.")
	untouched(t, st, "image_build_minutes")
	if err := s.SaveBuildLimits(ctx, owner, dom.BuildLimits{Minutes: 30, Memory: " 4G ", CPUs: 2, Pids: 100, DiskGiB: 5}); err != nil {
		t.Fatal(err)
	}
	if st.Row("image_build_memory") != `"4g"` || st.Row("image_build_cpus") != "2" || st.Row("image_build_minutes") != "30" {
		t.Errorf("rows %s %s %s", st.Row("image_build_memory"), st.Row("image_build_cpus"), st.Row("image_build_minutes"))
	}
	if h := st.History(); len(h) != 1 || h[0].Action != "settings.image_build" || h[0].Summary != "set the image build limits: 30 min, 4g memory, 2 cpus, 100 processes, 5 GiB disk" {
		t.Errorf("history %+v", h)
	}
	p, err := s.Limits(ctx)
	if err != nil || p.BuildProblem != "" || p.Build.Memory != "4g" {
		t.Errorf("the page reads what was saved: %+v %v", p, err)
	}
}

func TestRunLimits(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	for _, c := range [][2]int{{0, 5}, {10081, 5}, {5, 0}, {5, 721}} {
		refused(t, s.SaveRunLimits(ctx, owner, c[0], c[1]), 422, "from 1 to 10080")
	}
	untouched(t, st, "no_progress_minutes")
	if err := s.SaveRunLimits(ctx, owner, 30, 24); err != nil {
		t.Fatal(err)
	}
	if st.Row("no_progress_minutes") != "30" || st.Row("run_horizon_hours") != "24" || st.History()[0].Summary != "set the run limits: no progress for 30 minutes, horizon 24 hours" {
		t.Errorf("rows %s %s history %+v", st.Row("no_progress_minutes"), st.Row("run_horizon_hours"), st.History())
	}
}

func TestSaveLimitRefusesBeforeAnyWrite(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	for _, k := range []string{"", "paused", "nope", "egress_never_hosts"} {
		refused(t, s.SaveLimit(ctx, owner, k, "5"), 400, "no such setting")
	}
	refused(t, s.SaveLimit(ctx, owner, "backoff_minutes", "0"), 422, "Not saved: Wait before trying again (minutes) is a whole number from 1 to 1440.")
	refused(t, s.SaveLimit(ctx, owner, "backoff_minutes", "x"), 422, "whole number")
	untouched(t, st, "backoff_minutes")
	if err := s.SaveLimit(ctx, owner, "backoff_minutes", " 15 "); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveLimit(ctx, owner, "never_alone", "pay\n\n  delete  \n"); err != nil {
		t.Fatal(err)
	}
	h := st.History()
	if st.Row("backoff_minutes") != "15" || st.Row("never_alone") != `["pay","delete"]` || h[0].Action != "settings.backoff_minutes" || h[1].Summary != "set Never alone: the owner decides: pay; delete" {
		t.Errorf("rows %s %s history %+v", st.Row("backoff_minutes"), st.Row("never_alone"), h)
	}
}

func TestNeverHosts(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	for _, bad := range []string{"", "a b", "x.com/path", "*.x.com", "h:80"} {
		refused(t, s.AddNeverHost(ctx, owner, bad), 422, "is not a host name")
	}
	refused(t, s.AddNeverHost(ctx, owner, "A.Example.com."), 422, "is on the never list already.")
	refused(t, s.RemoveNeverHost(ctx, owner, "zzz.com"), 422, "zzz.com is not on the never list.")
	refused(t, s.RemoveNeverHost(ctx, owner, ""), 422, "is not on the never list.")
	untouched(t, st, "")
	if st.Row("egress_never_hosts") != `["a.example.com"]` {
		t.Fatalf("a refusal changed the list: %s", st.Row("egress_never_hosts"))
	}
	if err := s.AddNeverHost(ctx, owner, " b.com "); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveNeverHost(ctx, owner, "a.example.com"); err != nil {
		t.Fatal(err)
	}
	h := st.History()
	if st.Row("egress_never_hosts") != `["b.com"]` || h[0].Summary != "added b.com to the never list" || h[1].Summary != "removed a.example.com from the never list" || h[0].Action != "settings.never_hosts" {
		t.Errorf("list %s history %+v", st.Row("egress_never_hosts"), h)
	}
}

func TestNeverListUnreadableRefuses(t *testing.T) {
	st := memfake.New()
	s := &svc.Service{UoW: st}
	refused(t, s.AddNeverHost(context.Background(), owner, "b.com"), 503, "cannot be read")
	st.Set("egress_never_hosts", `"not a list"`)
	refused(t, s.RemoveNeverHost(context.Background(), owner, "b.com"), 503, "cannot be read")
	untouched(t, st, "")
}

func TestConfigRepo(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	for _, bad := range []string{"", "rel/path", "/srv/cfg/", "/srv/../srv/cfg"} {
		refused(t, s.SetConfigRepo(ctx, owner, bad), 422, "is not an absolute path")
	}
	refused(t, s.SetConfigRepo(ctx, owner, "/srv/other"), 422, "has no .git directory")
	untouched(t, st, "config_repo")
	if err := s.SetConfigRepo(ctx, owner, "/srv/cfg"); err != nil {
		t.Fatal(err)
	}
	if st.Row("config_repo") != `"/srv/cfg"` || st.History()[0].Summary != "set the config repository to /srv/cfg: an export also commits there" {
		t.Errorf("row %s history %+v", st.Row("config_repo"), st.History())
	}
	if err := s.ClearConfigRepo(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if st.Row("config_repo") != "" || st.History()[1].Summary != "cleared the config repository: an export is a download only" {
		t.Errorf("row %s history %+v", st.Row("config_repo"), st.History())
	}
	(&svc.Service{UoW: st}).SetConfigRepo(ctx, owner, "/srv/cfg")
	refused(t, (&svc.Service{UoW: st}).SetConfigRepo(ctx, owner, "/srv/cfg"), 503, "cannot look at the disk")
}

func TestNotifications(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	st.Set("ntfy_url", `"https://old.example"`)
	for name, in := range map[string]dom.Notifications{
		"topic": {Topic: "a b"}, "url": {URL: "http://example.com"}, "ci": {CIStaleHours: "0"}, "slow": {SlowFactor: "NaN"},
	} {
		if err := s.SaveNotifications(ctx, owner, in); err == nil {
			t.Errorf("%s: bad input accepted", name)
		}
	}
	untouched(t, st, "")
	if st.Topic(int64(owner)) != "old-topic" || st.Row("ntfy_url") != `"https://old.example"` {
		t.Fatal("a refusal changed something")
	}
	refused(t, s.SaveNotifications(ctx, owner, dom.Notifications{Topic: "x y"}), 400, "Not saved: a topic is 1 to 64 letters, digits, - or _.")
	refused(t, s.SaveNotifications(ctx, 99, dom.Notifications{}), 404, "no such user")
	if err := s.SaveNotifications(ctx, owner, dom.Notifications{Topic: "new", URL: "https://ntfy.sh", CIStaleHours: "12", SlowFactor: ""}); err != nil {
		t.Fatal(err)
	}
	if st.Topic(int64(owner)) != "new" || st.Row("ntfy_url") != `"https://ntfy.sh"` || st.Row("ci_stale_hours") != `"12"` || st.Row("card_slow_factor") != "" {
		t.Errorf("rows %s %s %s", st.Row("ntfy_url"), st.Row("ci_stale_hours"), st.Row("card_slow_factor"))
	}
	h := st.History()[0]
	if h.Action != "notify.settings.saved" || h.Link != "/settings/notifications" ||
		h.Summary != "notifications changed from topic old-topic, server https://old.example, CI limit - h, slow card - x, muted: - to topic new, server https://ntfy.sh, CI limit 12 h, slow card - x, muted: -" {
		t.Errorf("history %+v", h)
	}
	if !strings.Contains(string(h.Before), `"old-topic"`) || !strings.Contains(string(h.After), `"new"`) {
		t.Errorf("before/after %s %s", h.Before, h.After)
	}
}

// The phone switches: the muted causes are one row (a JSON list of cause names, in the page's order), saved with the page's one history row (before and after); a name that is
// no alert cause is refused before anything is written; none muted removes the row (everything pushes).
func TestPhoneSwitchesSaveTheMutedCauses(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	if m, err := s.MutedCauses(ctx); err != nil || len(m) != 0 {
		t.Fatalf("no row: %v %v", m, err)
	}
	refused(t, s.SaveNotifications(ctx, owner, dom.Notifications{Topic: "t", Muted: []string{"backup", "coffee"}}), 400, `no alert cause called "coffee"`)
	untouched(t, st, "notify_muted_causes")
	if err := s.SaveNotifications(ctx, owner, dom.Notifications{Topic: "t", Muted: []string{"host_units", "backup", "backup"}}); err != nil {
		t.Fatal(err)
	}
	if st.Row("notify_muted_causes") != `["backup","host_units"]` {
		t.Errorf("row %s", st.Row("notify_muted_causes"))
	}
	if m, _ := s.MutedCauses(ctx); strings.Join(m, ",") != "backup,host_units" {
		t.Errorf("read back %v", m)
	}
	h := st.History()[0]
	if !strings.Contains(string(h.Before), `"notify_muted_causes":null`) || !strings.Contains(string(h.After), `"notify_muted_causes":["backup","host_units"]`) || !strings.Contains(h.Summary, "muted: - to topic t") || !strings.HasSuffix(h.Summary, "muted: backup, host_units") {
		t.Errorf("history %s | %s | %s", h.Before, h.After, h.Summary)
	}
	if err := s.SaveNotifications(ctx, owner, dom.Notifications{Topic: "t"}); err != nil {
		t.Fatal(err)
	}
	if st.Row("notify_muted_causes") != "" {
		t.Errorf("an empty list left a row: %s", st.Row("notify_muted_causes"))
	}
	if h := st.History()[1]; !strings.Contains(string(h.Before), `"notify_muted_causes":["backup","host_units"]`) {
		t.Errorf("second history %s", h.Before)
	}
}

// The nightly backup's retention (the script ops/nightly-backup.sh reads both rows): whole numbers from 1, saved as numbers, shown as 14 and 8 while no row is set.
func TestBackupRetentionLimits(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	p, _ := s.Limits(ctx)
	got := map[string]dom.LimitRow{}
	for _, r := range p.Rows {
		got[r.Key] = r
	}
	if got["backup_keep_daily"].Value != "14" || got["backup_keep_weekly"].Value != "8" || !strings.Contains(got["backup_keep_daily"].Help, "this box and off it") {
		t.Errorf("rows %+v %+v", got["backup_keep_daily"], got["backup_keep_weekly"])
	}
	for _, v := range []string{"0", "-1", "x", "2.5", ""} {
		refused(t, s.SaveLimit(ctx, owner, "backup_keep_daily", v), 422, "whole number from 1 to")
	}
	untouched(t, st, "backup_keep_daily")
	if err := s.SaveLimit(ctx, owner, "backup_keep_weekly", " 12 "); err != nil {
		t.Fatal(err)
	}
	if st.Row("backup_keep_weekly") != "12" || st.History()[0].Action != "settings.backup_keep_weekly" {
		t.Errorf("row %s history %+v", st.Row("backup_keep_weekly"), st.History())
	}
	p, _ = s.Limits(ctx)
	for _, r := range p.Rows {
		if r.Key == "backup_keep_weekly" && r.Value != "12" {
			t.Errorf("saved value not shown: %+v", r)
		}
	}
}

func TestUnattendedOAuth(t *testing.T) {
	s, st := setup()
	if err := s.SetUnattendedOAuth(context.Background(), owner, true); err != nil {
		t.Fatal(err)
	}
	h := st.History()[0]
	if st.Row("allow_unattended_oauth") != "true" || h.Action != "setting.saved" || h.Summary != "allow_unattended_oauth set to true" {
		t.Errorf("row %s history %+v", st.Row("allow_unattended_oauth"), h)
	}
}

func TestAFailedUnitChangesNothing(t *testing.T) {
	s, st := setup()
	err := s.UoW.Do(context.Background(), func(ctx context.Context, r dom.Repos) error {
		if err := s.SetPaused(ctx, owner, true); !errors.Is(err, integrations.ErrNestedUnit) {
			t.Errorf("a nested unit: %v", err)
		}
		return errors.New("stop")
	})
	if err == nil || len(st.History()) != 0 {
		t.Fatal("a failed unit kept something")
	}
	if err := s.UoW.Read().Settings().Put(context.Background(), "x", []byte("1"), 1); !errors.Is(err, integrations.ErrReadOnly) {
		t.Errorf("a write through Read: %v", err)
	}
}

func TestLimitsPageSaysWhatIsUnreadable(t *testing.T) {
	s, st := setup()
	p, err := s.Limits(context.Background())
	if err != nil || p.BuildProblem == "" || !p.NoProgressUnreadable || p.NeverUnreadable || len(p.Never) != 1 || p.Paused || len(p.Rows) != len(dom.LimitRows) {
		t.Errorf("an instance without limits: %+v %v", p, err)
	}
	st.Set("paused", `"yes"`)
	if _, err := s.Limits(context.Background()); err == nil {
		t.Error("a paused row of the wrong type must be an error, not false")
	}
}

// The domain names the rows by config keys; the packages that read them at run time keep their own names. They are the same rows.

// The delegation switches: a missing row is off, the owner's save writes the row and a history row, a class that does not exist is refused, and the read is live (no cache).
func TestDeputyMaySwitchesDefaultOffAndAreReadLive(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	for _, c := range []string{"workflows", "agents", "environments", "projects", "limits", "integrations", "schedules", "resume", "never_alone"} {
		if on, err := s.DeputyMay(ctx, c); err != nil || on {
			t.Fatalf("%s: on %v err %v; a missing row is off", c, on, err)
		}
	}
	if err := s.SetDeputyMay(ctx, owner, "limits", true); err != nil {
		t.Fatal(err)
	}
	if st.Row("deputy_may_limits") != "true" || len(st.History()) != 1 || st.History()[0].Actor != int64(owner) {
		t.Errorf("row %q history %+v", st.Row("deputy_may_limits"), st.History())
	}
	if on, _ := s.DeputyMay(ctx, "limits"); !on {
		t.Error("the switch was written but not read")
	}
	st.Set("deputy_may_limits", "false") // changed behind the service: the next read sees it
	if on, _ := s.DeputyMay(ctx, "limits"); on {
		t.Error("a cached switch")
	}
	if m, _ := s.Delegation(ctx); len(m) != 12 || m["limits"] {
		t.Errorf("delegation %v", m)
	}
	refused(t, s.SetDeputyMay(ctx, owner, "deploy", true), 400, "no such class")
	refused(t, s.SetDeputyMay(ctx, 0, "limits", true), 400, "actor")
	if _, err := s.DeputyMay(ctx, "deploy"); err == nil {
		t.Error("an unknown class was read as off")
	}
}

// Slice 5 (DO knowledge): one setting names the project whose repository a card-less run (a chat, a check) reads. That project already holds the repository, the code host's token and
// the webhook, so nothing is made twice. Only a project with a repository may be named; "" takes it back.
func TestTheSourceProjectIsOneSettingNamingAProjectWithARepository(t *testing.T) {
	s, st := setup()
	st.AddCodeProject("paranoia")
	st.AddCodeProject("site")
	ctx := context.Background()

	p, err := s.SourceProject(ctx)
	if err != nil || p.Current != "" || len(p.Options) != 2 || p.Options[0] != "paranoia" {
		t.Fatalf("nothing is named at first and the projects with a repository are offered: %+v %v", p, err)
	}
	refused(t, s.SetSourceProject(ctx, owner, "no-such"), 422, "no-such")
	refused(t, s.SetSourceProject(ctx, owner, "ao"), 422, "ao")
	untouched(t, st, "source_project")
	if err := s.SetSourceProject(ctx, 0, "paranoia"); err == nil {
		t.Fatal("a save with no actor was accepted")
	}
	if err := s.SetSourceProject(ctx, owner, "paranoia"); err != nil {
		t.Fatal(err)
	}
	if st.Row("source_project") != `"paranoia"` || st.UpdatedBy("source_project") != int64(owner) {
		t.Fatalf("row %s by %d", st.Row("source_project"), st.UpdatedBy("source_project"))
	}
	if h := st.History(); len(h) != 1 || h[0].Action != "settings.source_project" || !strings.Contains(h[0].Summary, "paranoia") {
		t.Fatalf("history: %+v", h)
	}
	if p, _ := s.SourceProject(ctx); p.Current != "paranoia" {
		t.Fatalf("current: %+v", p)
	}
	if err := s.SetSourceProject(ctx, owner, ""); err != nil || st.Row("source_project") != "" {
		t.Fatalf("clearing: %v, row %q", err, st.Row("source_project"))
	}
}

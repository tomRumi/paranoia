package setup_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

// fn-must M3: the four settings the engine and the broker read (max_agents_global, backoff_minutes, restore_point_max_age_minutes, never_alone) are rows on Settings > Limits, one each,
// showing the seeded value; the owner saves each, the row holds what he typed, a value out of bounds is refused in words and changes nothing.
func TestTheFourSettingsAreRowsOnTheLimitsPage(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	_, page := s.get(boss, "/settings/limits")
	for _, want := range []string{`id="lim-max_agents_global" name="value" value="3"`, `id="lim-backoff_minutes" name="value" value="5"`, `id="lim-restore_point_max_age_minutes" name="value" value="60"`, `id="lim-research_wait_minutes" name="value" value="10"`, `id="lim-backup_keep_daily" name="value" value="14"`, `id="lim-backup_keep_weekly" name="value" value="8"`, "applied on this box and off it", ">big UI or UX\narchitecture or data\nirreversible or outward-facing\nspending</textarea>"} {
		if !strings.Contains(page, want) {
			t.Fatalf("the Limits page does not show %q (the seeded value) as a row:\n%s", want, page)
		}
	}
	read := func(key string) string {
		var v string
		s.pool.QueryRow(context.Background(), `SELECT value::text FROM ao.settings WHERE key=$1`, key).Scan(&v)
		return v
	}
	for key, val := range map[string]string{"max_agents_global": "7", "backoff_minutes": "2", "restore_point_max_age_minutes": "30", "research_wait_minutes": "15", "never_alone": "spending\n\n  a public name \n"} {
		if code, body := s.post(boss, "/settings/limit", url.Values{"key": {key}, "value": {val}}); code != 200 || !strings.Contains(body, "Saved") {
			t.Fatalf("saving %s: %d %s", key, code, body)
		}
	}
	for key, want := range map[string]string{"max_agents_global": "7", "backoff_minutes": "2", "restore_point_max_age_minutes": "30", "research_wait_minutes": "15", "never_alone": `["spending", "a public name"]`} {
		if got := read(key); got != want {
			t.Errorf("setting %s = %s, want %s", key, got, want)
		}
	}
	if code, body := s.post(boss, "/settings/limit", url.Values{"key": {"backoff_minutes"}, "value": {"0"}}); code != 422 || !strings.Contains(body, "whole number from 1") || read("backoff_minutes") != "2" {
		t.Fatalf("an out-of-bounds value must be refused in words and change nothing: %d", code)
	}
	if code, _ := s.post(s.client("guest"), "/settings/limit", url.Values{"key": {"backoff_minutes"}, "value": {"9"}}); code != 403 || read("backoff_minutes") != "2" {
		t.Fatalf("a member changed a limit: %d", code)
	}
	if n := s.count(`SELECT count(*) FROM ao.history WHERE action LIKE 'settings.%' AND summary LIKE 'set %'`); n < 4 {
		t.Fatalf("each save is a history row: %d", n)
	}
}

// Journey 1 UX: the Settings page says Settings in its trail (as the menu does), and its words are the owner's: no Horizon, no ask_owner, no "restore point is fresh".
func TestLimitsPageUsesTheMenusNameAndPlainWords(t *testing.T) {
	s := newSite(t)
	_, page := s.get(s.client("boss"), "/settings/limits")
	crumbs := page[strings.Index(page, `class="crumbs"`):]
	crumbs = crumbs[:strings.Index(crumbs, "ph-a")]
	if !strings.Contains(crumbs, "Settings") || strings.Contains(crumbs, "Setup") || !strings.Contains(crumbs, "Limits") {
		t.Fatalf("the trail must read Settings > Limits: %s", crumbs)
	}
	for _, bad := range []string{"Horizon", "horizon", "ask_owner", "no_progress_minutes", "run_horizon_hours", "estore point is fresh"} {
		if strings.Contains(strings.ReplaceAll(strings.ReplaceAll(page, `name="run_horizon_hours"`, ""), `name="no_progress_minutes"`, ""), bad) {
			t.Errorf("the Limits page still says %q", bad)
		}
	}
	for _, want := range []string{"Longest a run may take", "Rollback copy stays current"} {
		if !strings.Contains(page, want) {
			t.Errorf("the Limits page lacks %q", want)
		}
	}
	_, cfg := s.get(s.client("boss"), "/settings/config")
	if c := cfg[strings.Index(cfg, `class="crumbs"`):]; strings.Contains(c[:strings.Index(c, "ph-a")], "Setup") {
		t.Fatal("the Config page's trail starts at Setup, not Settings")
	}
}

// Slice 9B: the bounds of the broker's SSH tool are rows on the Limits page, seeded (a command may run 60 seconds and keep 64 KiB), saved by the owner, refused in words out of bounds.
func TestTheSSHBoundsAreRowsOnTheLimitsPage(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	_, page := s.get(boss, "/settings/limits")
	for _, want := range []string{`id="lim-ssh_timeout_seconds" name="value" value="60"`, `id="lim-ssh_output_kib" name="value" value="64"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("the Limits page does not show %q:\n%s", want, page)
		}
	}
	if code, body := s.post(boss, "/settings/limit", url.Values{"key": {"ssh_output_kib"}, "value": {"128"}}); code != 200 || !strings.Contains(body, "Saved") {
		t.Fatalf("saving the SSH output bound: %d %s", code, body)
	}
	if code, body := s.post(boss, "/settings/limit", url.Values{"key": {"ssh_timeout_seconds"}, "value": {"0"}}); code != 422 || !strings.Contains(body, "whole number from 1 to 3600") {
		t.Fatalf("a time limit of zero must be refused in words: %d %s", code, body)
	}
}

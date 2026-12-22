package memory_test

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"agent_orchestrator/pkg/memory"
)

// The shared notes have their own page: the shipped defaults carry a badge and the page says they are optional; the owner retires one, as on a project's page, and the history row has no project.
func TestSharedNotesPageListsDefaultsAndRetires(t *testing.T) {
	fm := &fakeMem{notes: []memory.Note{
		{Short: "aaaa1111", Status: "active", Kind: memory.DefaultKind, Author: "owner", Text: "default rule gui-first: configure in the GUI"},
		{Short: "bbbb2222", Status: "active", Kind: memory.SeedKind, Author: "owner", Text: "factory runs: one container per run"}}}
	pool, login, do := memEnv(t, fm)
	boss, ctx := login("boss"), context.Background()
	if code, body := do(boss, "GET", "/memory/shared", nil); code != 200 || !strings.Contains(body, "No memory service is connected") || strings.Contains(body, "gui-first") {
		t.Fatalf("with no shared memory: %d %q", code, body)
	}
	pool.Exec(ctx, `INSERT INTO ao.secret_refs(name,bao_path,bao_field) VALUES ('memory/ao-shared/admin','agent_orchestrator/memory/ao-shared','admin')`)
	_, body := do(boss, "GET", "/memory/shared", nil)
	for _, want := range []string{"Shared notes", "no part of the app", "an update never brings one back", "gui-first", "factory runs", `data-active="aaaa1111"`, `/memory/shared/retire`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if n := strings.Count(body, "data-default"); n != 1 {
		t.Errorf("%d default badges, want one (only the default note carries it)", n)
	}
	if _, idx := do(boss, "GET", "/memory", nil); !strings.Contains(idx, `href="/memory/shared"`) {
		t.Errorf("Resources → Memory does not link the shared notes")
	}
	if code, _ := do(login("guest"), "POST", "/memory/shared/retire", url.Values{"id": {"aaaa1111"}}); code != 403 {
		t.Errorf("a member retired a shared note: %d", code)
	}
	if code, _ := do(boss, "POST", "/memory/shared/retire", url.Values{"id": {"aaaa1111"}}); code != 303 {
		t.Fatalf("retire: %d", code)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='memory.retired' AND project_id IS NULL AND summary LIKE '%gui-first%'`).Scan(&n)
	if n != 1 {
		t.Errorf("%d history rows for the retired shared note, want one with no project", n)
	}
	if _, body = do(boss, "GET", "/memory/shared", nil); strings.Contains(body, "gui-first") {
		t.Errorf("the retired note is still listed")
	}
	for _, c := range fm.calls {
		if !strings.HasPrefix(c, "ao-shared admin ") || !strings.HasSuffix(c, " ao-shared") {
			t.Errorf("a call went to %q: only the shared namespace", c)
		}
	}
}

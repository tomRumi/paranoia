package setup_test

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"

	"agent_orchestrator/pkg/store"
)

// Project settings renames and deletes a tag in one place; only the owner may, and a refused rename says why and leaves the rest of the page as saved.
func TestProjectSettingsRenamesAndDeletesATag(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	boss, guest := s.client("boss"), s.client("guest")
	cards := &store.Cards{DB: s.pool}
	var by int64
	s.pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='boss'`).Scan(&by)
	if _, err := s.pool.Exec(ctx, `UPDATE ao.projects SET goals='Sell more shoes' WHERE slug='demo'`); err != nil {
		t.Fatal(err)
	}
	key, err := cards.CreateCard(ctx, store.NewCard{Project: "demo", Title: "t", Tags: []string{"UI", "Shop"}, List: "later", By: contract.ActorID(by)})
	if err != nil {
		t.Fatal(err)
	}
	id := func(name string) string {
		var n int64
		s.pool.QueryRow(ctx, `SELECT id FROM ao.tags WHERE name=$1`, name).Scan(&n)
		return strconv.FormatInt(n, 10)
	}
	ui, path := id("UI"), "/projects/demo/settings"
	code, page := s.get(boss, path)
	for _, want := range []string{`id="project-tags"`, `data-tag="UI"`, `data-tag="Shop"`, "1 card", "It is removed from 1 card."} {
		if code != 200 || !strings.Contains(page, want) {
			t.Fatalf("settings (%d) lack %q", code, want)
		}
	}
	rename := func(v string) url.Values { return url.Values{"action": {"rename"}, "name": {v}} }
	if code, _ := s.post(guest, "/projects/demo/tags/"+ui, rename("Mine")); code != 403 {
		t.Errorf("a member renamed a tag: %d", code)
	}
	code, page = s.post(boss, "/projects/demo/tags/"+ui, rename("shop"))
	if code < 400 || !strings.Contains(page, "already has a tag") || !strings.Contains(page, "Sell more shoes") {
		t.Errorf("refused rename: %d, reason or goals missing", code)
	}
	if code, page = s.post(boss, "/projects/demo/tags/"+ui, rename("Interface")); code >= 400 {
		t.Fatalf("rename: %d %s", code, page)
	}
	if code, page = s.post(boss, "/projects/demo/tags/"+ui, url.Values{"action": {"delete"}}); code >= 400 {
		t.Fatalf("delete: %d %s", code, page)
	}
	if n := s.count(`SELECT count(*) FROM ao.tags`); n != 1 {
		t.Errorf("%d tags left, want Shop alone", n)
	}
	if n := s.count(`SELECT count(*) FROM ao.history WHERE actor_id=$1 AND (summary='renamed the tag UI to Interface' OR summary=$2)`, by, "deleted the tag Interface from "+key); n != 2 {
		t.Errorf("%d history rows, want the rename and the delete", n)
	}
}

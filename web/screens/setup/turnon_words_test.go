package setup_test

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/store/dbtest"
)

// Journey 4.1 (2026-11-21): turning a project on that cannot run its workflow is refused in the owner's words: quotes shown once (never as &#34;), no internal word (server slot, node
// ids, workflow binding), and what to do with a link to the page where it is done.
func TestTurnOnRefusalIsPlainAndLinksToTheFix(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	ctx := context.Background()
	dbtest.Project(t, ctx, s.pool, "software", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id,active) SELECT 'bare','BAR','software',w.id,false FROM ao.workflows w WHERE w.slug='software' RETURNING id`)
	v := url.Values{"goals": {"Ship it well."}, "max_agents": {"2"}, "review_rounds": {"3"}, "wip_limit": {"1"}, "active": {"on"}}
	code, body := s.post(boss, "/projects/bare/settings", v)
	if code != 422 {
		t.Fatalf("turn-on of a project that cannot run: %d\n%s", code, body)
	}
	i := strings.Index(body, `id="refusal"`)
	if i < 0 {
		t.Fatalf("no refusal box:\n%s", body)
	}
	box := body[i:]
	box = box[:strings.Index(box, "</div></div>")]
	for _, bad := range []string{"&amp;", "&#34;", "server slot", "slot ", "digest", "bare: "} {
		if strings.Contains(box, bad) {
			t.Errorf("the refusal holds %q (internal word, or quotes shown as entities):\n%s", bad, box)
		}
	}
	if m := regexp.MustCompile(`\bn\d{1,2}\b`).FindString(box); m != "" {
		t.Errorf("the refusal shows the node id %q:\n%s", m, box)
	}
	if !strings.Contains(box, `href="/projects/bare/container`) && !strings.Contains(box, `href="/projects/bare/targets`) && !strings.Contains(box, `href="/projects/bare/settings`) {
		t.Errorf("no link to the page that fixes it:\n%s", box)
	}
	if !strings.Contains(box, "Fix") && !strings.Contains(box, "Open") && !strings.Contains(box, "Choose") {
		t.Errorf("the refusal says no action:\n%s", box)
	}
}

// The Active box is the same switch as the overview's: turning a project on from Settings writes the history row in the same transaction, and a row that cannot be written leaves it off.
func TestSettingsActiveFlipWritesItsHistoryRowOrDoesNothing(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	ctx := context.Background()
	s.pool.Exec(ctx, `UPDATE ao.projects SET active=false WHERE slug='demo'`)
	v := url.Values{"goals": {"Ship it well."}, "max_agents": {"2"}, "review_rounds": {"3"}, "wip_limit": {"1"}, "active": {"on"}, "evidence_kind": {"files"}}
	for _, q := range []string{
		`CREATE FUNCTION ao.t_nohist() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no history'; END $$`,
		`CREATE TRIGGER t_nohist BEFORE INSERT ON ao.history FOR EACH ROW WHEN (NEW.summary LIKE 'switched demo on%') EXECUTE FUNCTION ao.t_nohist()`} {
		if _, err := s.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if code, body := s.post(boss, "/projects/demo/settings", v); code == 303 {
		t.Fatalf("saved although the history row was refused: %s", body)
	}
	if s.count(`SELECT count(*) FROM ao.projects WHERE slug='demo' AND active`) != 0 {
		t.Error("the project went on with no history row")
	}
	s.pool.Exec(ctx, `DROP TRIGGER t_nohist ON ao.history`)
	if code, body := s.post(boss, "/projects/demo/settings", v); code != 303 {
		t.Fatalf("turn on from Settings: %d\n%s", code, body)
	}
	if s.count(`SELECT count(*) FROM ao.projects WHERE slug='demo' AND active`) != 1 || s.count(`SELECT count(*) FROM ao.history WHERE summary LIKE 'switched demo on%'`) != 1 {
		t.Error("on, with exactly one history row, expected")
	}
}

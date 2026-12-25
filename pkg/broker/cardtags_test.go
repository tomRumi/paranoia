package broker

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/contract"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// create_card's tags are written by the broker under its own database role (ao_broker), in the transaction that makes the card; with `project` named, the names are that project's.
func TestCreateCardWithTagsAsTheBrokerRole(t *testing.T) {
	w := newWorld(t, opts{mode: "rw", perms: &contract.Perms{Fields: map[string]string{"description": "ro", "criteria_text": "ro", "criteria_grades": "ro"}, Actions: map[string]bool{"create_card": true, "create_card_any_project": true}}})
	cfg, err := pgxpool.ParseConfig(w.dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error { _, err := c.Exec(ctx, `SET ROLE ao_broker`); return err }
	bp, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bp.Close)
	w.serve()
	w.b.Pool = bp // from here the tool calls run as the broker's role (the grant is recorded by the launcher's)

	for _, args := range []map[string]any{
		{"title": "Here", "tags": []string{"UI", " Blog "}},
		{"title": "Again", "tags": []string{"ui"}},
		{"title": "There", "project": "second", "tags": []string{"UI"}},
	} {
		if out, isErr := createIn(t, w, args); isErr {
			t.Fatalf("create_card %v: %s", args, out)
		}
	}
	got := w.q(`(SELECT string_agg(c.title||':'||p.slug||':'||tp.slug||':'||t.name, ' ' ORDER BY c.id, t.name) FROM ao.card_tags ct JOIN ao.cards c ON c.id=ct.card_id JOIN ao.projects p ON p.id=c.project_id JOIN ao.tags t ON t.id=ct.tag_id JOIN ao.projects tp ON tp.id=t.project_id)`)
	if want := "Here:demo:demo:Blog Here:demo:demo:UI Again:demo:demo:UI There:second:second:UI"; got != want {
		t.Fatalf("tags:\n got %q\nwant %q", got, want)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history h JOIN ao.runs r ON r.id=$1 WHERE h.action='card.tags_edited' AND h.kind='run' AND h.run_id=r.id AND h.actor_id=r.agent_id)`, w.runID); n != "3" {
		t.Errorf("%s history rows name the run, want 3", n)
	}
	// a refused tag makes no card
	before := w.q(`(SELECT count(*) FROM ao.cards)`)
	if out, isErr := createIn(t, w, map[string]any{"title": "No", "tags": []string{"a,b"}}); !isErr {
		t.Fatalf("a tag with a comma was accepted: %s", out)
	}
	if after := w.q(`(SELECT count(*) FROM ao.cards)`); after != before {
		t.Fatalf("a refused call left a card: %s then %s", before, after)
	}
}

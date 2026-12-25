package moves_test

import (
	"encoding/json"
	"strings"
	"testing"
)

// The deputy-owner makes a card with tags (file_proposal), reads them back (get_card) and changes them (cards_edit); the history names the deputy-owner.
func TestTheDeputyOwnerSetsAndReadsACardsTags(t *testing.T) {
	r := newRig(t)
	g := r.gateway()
	g.cardsClass(true)
	if _, err := r.tool("file_proposal", map[string]any{"project": "demo", "title": "tagged", "evidence": "seen", "change": "do it", "tags": []string{"UI", "DB"}}); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := r.pool.QueryRow(r.ctx, `SELECT id FROM ao.cards WHERE title='tagged'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		out, err := r.tool("get_card", map[string]any{"card": r.keyOf(id)})
		if err != nil {
			t.Fatal(err)
		}
		var c struct{ Tags []string }
		if err := json.Unmarshal([]byte(out), &c); err != nil {
			t.Fatal(err)
		}
		return strings.Join(c.Tags, ",")
	}
	if got := read(); got != "DB,UI" {
		t.Fatalf("get_card: %s", got)
	}
	g.ok("cards_edit", map[string]any{"card": r.keyOf(id), "tags": []string{"Blog"}})
	if got := read(); got != "Blog" {
		t.Fatalf("get_card after the edit: %s", got)
	}
	if n := r.count(`SELECT count(*) FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.card_id=(SELECT id FROM ao.cards WHERE title='tagged') AND h.action='card.tags_edited' AND a.kind<>'user'`); n != 2 {
		t.Errorf("%d history rows by the deputy-owner, want 2", n)
	}
}

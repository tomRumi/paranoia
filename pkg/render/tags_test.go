package render_test

import (
	"fmt"
	"strings"
	"testing"

	"agent_orchestrator/pkg/store"
)

// history.md names the card's tags and the project's tag names; a long list is cut and says so.
func TestHistoryNamesTagsAndSaysWhenTheListIsCut(t *testing.T) {
	ctx, pool := resumedCard(t, "tg", 7802)
	var card, by int64
	if err := pool.QueryRow(ctx, `SELECT card_id, agent_id FROM ao.runs WHERE run_key='tg-now'`).Scan(&card, &by); err != nil {
		t.Fatal(err)
	}
	var names []string
	for i := range 45 {
		names = append(names, fmt.Sprintf("tag%02d", i))
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := store.AddTags(ctx, tx, card, store.Writer{Actor: by, Kind: "run"}, names); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	files := wake(t, ctx, pool, "tg-now", "deliver")
	history := string(files["inbox/history.md"])
	for _, want := range []string{"Tags of this card: tag00, tag01", "Tag names of this project: tag00, tag01", "tag39 (and 5 more) ... (cut; whole text: /inbox/tags-all.md, "} {
		if !strings.Contains(history, want) {
			t.Errorf("history.md lacks %q:\n%s", want, history)
		}
	}
	if all := string(files["inbox/tags-all.md"]); !strings.HasSuffix(all, "\ntag44\n") {
		t.Errorf("tags-all.md lacks the last name: %q", all)
	}
}

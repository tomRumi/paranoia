package work

import (
	"strings"
	"testing"
)

// The tile of a card that was not started shows the first line of its notes in plain words.
func TestTheIdleTileShowsTheNotesWithoutMarks(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	key, _ := waitCard(t, ctx, pool, "not started", "idle", "", "", "")
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET body_md=$2 WHERE title=$1`, "not started", "**Why:** the `list` shows [marks](/card/DEMO-901)\n\nMore."); err != nil {
		t.Fatal(err)
	}
	if tl := tile(get(t, c, base+"/board/demo"), key); !strings.Contains(tl, ">Why: the list shows marks</div>") {
		t.Errorf("the tile shows the marks:\n%s", tl)
	}
}

package work

import (
	"slices"
	"strings"
	"testing"
)

// The Backlog lists high, then normal, then low, newest first within a priority, in Qualified and in Keep for later; the other columns stay newest first, whatever the priority.
func TestTheBacklogListsHigherPriorityFirst(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	add := func(title, state, priority, list string) string {
		key, _ := waitCard(t, ctx, pool, title, state, "", "", "")
		if _, err := pool.Exec(ctx, `UPDATE ao.cards SET priority=$2, backlog_list=$3, stage_key=CASE WHEN state='idle' THEN 'backlog' ELSE stage_key END
			WHERE title=$1`, title, priority, list); err != nil {
			t.Fatal(err)
		}
		return key
	}
	lists := map[string][]string{}
	for _, list := range []string{"qualified", "later"} {
		high1 := add(list+" high old", "idle", "high", list)
		low := add(list+" low", "idle", "low", list)
		normal1 := add(list+" normal old", "idle", "normal", list)
		high2 := add(list+" high new", "idle", "high", list)
		normal2 := add(list+" normal new", "idle", "normal", list)
		lists[list] = []string{high2, high1, normal2, normal1, low}
	}
	working := []string{add("work high old", "running", "high", "qualified"), add("work normal new", "running", "normal", "qualified")}
	page := get(t, c, base+"/board/demo")
	order := func(of []string) []string { // the keys as the page lists them, top to bottom
		keys := slices.Clone(of)
		slices.SortFunc(keys, func(a, b string) int {
			return strings.Index(page, `data-card="`+a+`"`) - strings.Index(page, `data-card="`+b+`"`)
		})
		return keys
	}
	for name, l := range lists {
		if got := order(l); !slices.Equal(got, l) {
			t.Errorf("%s: the board shows %v, want %v", name, got, l)
		}
	}
	want := []string{working[1], working[0]}
	if got := order(working); !slices.Equal(got, want) {
		t.Errorf("a working column: the board shows %v, want newest first %v", got, want)
	}
}

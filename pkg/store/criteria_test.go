package store_test

import (
	"context"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// Every change of a criteria row is a version in the history (the pattern the scope uses): an edit, a grade and a delete each keep the row as it was, attributed, and RestoreCriterion puts a row back to
// an earlier version, a deleted one too, at its old id, with its old grade and who set it. The restore is a change of its own, so it has a version too.
func TestAnEarlierVersionOfACriterionCanBeRestoredEvenAfterADelete(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var actor, wf int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','owner-c') RETURNING id`).Scan(&actor)
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, wf)
	by := contract.ActorID(actor)
	cards := &store.Cards{DB: pool, Files: t.TempDir(), MaxFile: 1 << 20}
	key, err := cards.CreateCard(ctx, store.NewCard{Project: "p", Title: "t", Criteria: []string{"the menu opens", "the logo is clear"}, By: by})
	if err != nil {
		t.Fatal(err)
	}
	var card int64
	pool.QueryRow(ctx, `SELECT id FROM ao.cards WHERE title='t'`).Scan(&card)
	rows := func() string {
		var s string
		pool.QueryRow(ctx, `SELECT coalesce(string_agg(id||'='||text||'='||coalesce(passed::text,'-')||'='||coalesce(set_by,''), '; ' ORDER BY ordinal),'') FROM ao.card_criteria WHERE card=$1`, card).Scan(&s)
		return s
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(cards.GradeCriterion(ctx, key, "A1", "pass", by))
	must(cards.EditCriterion(ctx, key, "A1", "the menu opens on tap", by))
	must(cards.DeleteCriterion(ctx, key, "A2", by))
	if got := rows(); got != "A1=the menu opens on tap=-=" {
		t.Fatalf("after the edit and the delete: %q", got)
	}
	vs, err := store.Versions(ctx, pool, card)
	if err != nil || len(vs) != 3 {
		t.Fatalf("grade, edit and delete each replaced a version: %d %v", len(vs), err)
	}
	// newest first: the delete (A2 as it was), the edit (A1 as it was, graded pass by the owner), the grade (A1 as it was, not tested)
	if vs[0].Row.ID != "A2" || vs[0].Live || vs[0].By != "owner-c" || vs[1].Row.Text != "the menu opens" || vs[1].Row.Passed == nil || !*vs[1].Row.Passed {
		t.Fatalf("versions: %+v", vs)
	}
	must(cards.RestoreCriterion(ctx, key, vs[0].HistoryID, by)) // the deleted row comes back, at the end, with its id
	must(cards.RestoreCriterion(ctx, key, vs[1].HistoryID, by)) // the edited row goes back to its words and its pass, set by the owner who gave it
	if got := rows(); got != "A1=the menu opens=true=owner-c; A2=the logo is clear=-=" {
		t.Fatalf("after the restores: %q", got)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='card.criteria_edited' AND summary LIKE 'restored%'`, card).Scan(&n)
	if n != 2 {
		t.Errorf("a restore is a change with its own history row, got %d", n)
	}
	// a version that is none of this card's criteria is refused in words
	err = cards.RestoreCriterion(ctx, key, 999999, by)
	if err == nil || !strings.Contains(err.Error(), "not one of this card's criteria") {
		t.Errorf("a version of no card's criteria: %v", err)
	}
}

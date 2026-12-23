package moves_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
	deputytools "agent_orchestrator/pkg/deputy/tools"
	"agent_orchestrator/pkg/store"
)

// The deputy-owner's own tools and a card's criteria: file_proposal files them with the card, get_card reads them back.

func (r *rig) tool(name string, in map[string]any) (string, error) {
	r.t.Helper()
	g := r.gateway()
	s := deputytools.New(deputytools.Deps{DB: r.pool, Cards: &store.Cards{DB: r.pool},
		Who:     func(context.Context, int64) (deputy.Caller, error) { return deputy.Caller{Kind: "chat"}, nil },
		ActorID: func(context.Context) (contract.ActorID, error) { return g.do, nil }}, "tok")
	raw, _ := json.Marshal(in)
	return s.Call(r.ctx, 1, name, string(raw))
}

func TestAProposalFilesItsCriteriaOrNoCardAtAll(t *testing.T) {
	r := newRig(t)
	cards := func() int { return r.count(`SELECT count(*) FROM ao.cards`) }
	proposal := func(title string, criteria []string) error {
		in := map[string]any{"project": "demo", "title": title, "evidence": "seen", "change": "do it"}
		if criteria != nil {
			in["criteria"] = criteria
		}
		_, err := r.tool("file_proposal", in)
		return err
	}
	before := cards()
	refusedWith(t, proposal("one refused", []string{"kept out", " "}), "Criterion 2")
	refusedWith(t, proposal("too long", []string{strings.Repeat("a", 2001)}), "Criterion 1")
	if n := cards(); n != before {
		t.Fatalf("a refused proposal filed %d cards", n-before)
	}
	for title, want := range map[string]struct {
		in   []string
		rows string
	}{"with": {[]string{"first", "second"}, "A1=first; A2=second"}, "without": {nil, ""}} {
		if err := proposal(title, want.in); err != nil {
			t.Fatalf("%s: %v", title, err)
		}
		var id int64
		if err := r.pool.QueryRow(r.ctx, `SELECT id FROM ao.cards WHERE title=$1`, title).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if got := r.criteria(id); got != want.rows {
			t.Errorf("%s: criteria %q, want %q", title, got, want.rows)
		}
	}
}

func TestGetCardListsTheCriteriaWithTheirGrades(t *testing.T) {
	r := newRig(t)
	id := r.card("demo", "graded") // A1, passed
	r.exec(`INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) VALUES ($1,'A2',2,'does not work',false,'test',now()), ($1,'A3',3,'not looked at',NULL,NULL,NULL)`, id)
	out, err := r.tool("get_card", map[string]any{"card": r.keyOf(id)})
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Criteria []struct{ ID, Text, Grade string }
	}
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, k := range c.Criteria {
		got = append(got, k.ID+" "+k.Text+": "+k.Grade)
	}
	if want := "A1 the work is done: pass; A2 does not work: fail; A3 not looked at: not tested"; strings.Join(got, "; ") != want {
		t.Errorf("get_card lists %q, want %q", strings.Join(got, "; "), want)
	}
}

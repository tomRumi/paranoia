package actions_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

// cards_edit passes on only what was sent: a field left out reaches the store as nil (unchanged), an empty tag list as an empty list (all off).
func TestCardsEditSendsOnlyWhatChanges(t *testing.T) {
	r := &rec{}
	g, _, _ := gateway(r, "cards")
	do := func(in string) error {
		r.edit = nil
		_, err := g.Do(context.Background(), deputy, "cards_edit", json.RawMessage(in))
		return err
	}
	for in, want := range map[string][]string{`{"card":"SHOP-1","tags":["UI","DB"]}`: {"UI", "DB"}, `{"card":"SHOP-1","tags":[]}`: {}} {
		if err := do(in); err != nil {
			t.Fatal(err)
		}
		title, body, tags := r.edit[0].(*string), r.edit[1].(*string), r.edit[2].(*[]string)
		if title != nil || body != nil || tags == nil || !slices.Equal(*tags, want) {
			t.Errorf("%s: title %v body %v tags %v", in, title, body, tags)
		}
	}
	if err := do(`{"card":"SHOP-1","title":"t"}`); err != nil || r.edit[2].(*[]string) != nil {
		t.Errorf("a title alone: %v %v", err, r.edit)
	}
	if err := do(`{"card":"SHOP-1"}`); err == nil || r.edit != nil {
		t.Errorf("nothing to edit must be refused: %v %v", err, r.edit)
	}
}

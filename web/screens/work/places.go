package work

import (
	"encoding/json"
	"net/http"
	"strconv"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/web/core"
)

// placesVM is what the comparison of the card's places with the cards in work found (PAR-298): the cards it waits for with the owner's way past them, or why it was not compared.
type placesVM struct {
	Waiting []placesWait
	After   string // the cards the button was shown for
	Notes   []string
	Can     bool // the viewer is the owner
}

type placesWait struct {
	Card  string
	Files []string
}

func (w *W) places(r *http.Request, u *core.User, cardID int64) *placesVM {
	var raw []byte
	var ready bool
	var s contract.PlacesState
	err := w.DB.QueryRow(r.Context(), `SELECT places, state='ready' FROM ao.cards WHERE id=$1 AND state NOT IN ('idle','done') AND places->>'placement' = placement_seq::text`, cardID).Scan(&raw, &ready)
	if err != nil || json.Unmarshal(raw, &s) != nil {
		return nil
	}
	if !ready { // blocked or cancelled: it does not start by itself, and the press would be refused
		s.Waiting = nil
	}
	v := &placesVM{After: engine.WaitsFor(s.Waiting), Can: u.CanDecide()}
	for _, c := range s.Waiting {
		if n := len(v.Waiting); n == 0 || v.Waiting[n-1].Card != c.Card {
			v.Waiting = append(v.Waiting, placesWait{Card: c.Card})
		}
		last := &v.Waiting[len(v.Waiting)-1]
		last.Files = append(last.Files, c.File)
	}
	switch s.Passed {
	case contract.PlacesUnknown:
		v.Notes = append(v.Notes, "The places this card changes were not known before building, so it was not compared with the cards in work.")
	case contract.PlacesFailed:
		v.Notes = append(v.Notes, "The places this card changes could not be compared with the cards in work, so it did not wait: "+s.Why)
	}
	for _, f := range s.Folders {
		v.Notes = append(v.Notes, strconv.Quote(f)+" is no file on main: a folder is not a place, so it makes no card wait.")
	}
	return v
}

func (w *W) cardStartAnyway(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	id, _, ok := w.cardRef(r, key)
	if !ok {
		notFound(wr)
		return
	}
	r.ParseForm()
	placement, _ := strconv.Atoi(r.PostForm.Get("placement"))
	_, err := w.apply(r, u, contract.Command{Kind: "start_anyway", Card: id, Option: r.PostForm.Get("after"), Placement: placement}, r.PostForm.Get("cmd"))
	w.afterAction(wr, r, u, key, err, "")
}

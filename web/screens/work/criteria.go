package work

import (
	"net/http"
	"strconv"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

// cardCriteria is the owner's criteria table: one POST, the op field says which edit (add, edit, up, down, delete) or grade (pass, fail, clear).
func (w *W) cardCriteria(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	r.ParseForm()
	var err error = contract.Refuse(403, "you may not change cards")
	if u.MoveRole() != "" {
		f, by, ctx := r.PostForm, contract.ActorID(u.ID), r.Context()
		switch op := f.Get("op"); op {
		case "add":
			err = w.Cards.AddCriterion(ctx, key, f.Get("text"), by)
		case "edit":
			err = w.Cards.EditCriterion(ctx, key, f.Get("id"), f.Get("text"), by)
		case "up", "down":
			err = w.Cards.MoveCriterion(ctx, key, f.Get("id"), op, by)
		case "delete":
			err = w.Cards.DeleteCriterion(ctx, key, f.Get("id"), by)
		case "restore":
			v, perr := strconv.ParseInt(f.Get("version"), 10, 64)
			if perr != nil {
				err = store.ErrInput("Choose a version to restore.")
			} else {
				err = w.Cards.RestoreCriterion(ctx, key, v, by)
			}
		case "pass", "fail", "clear":
			err = w.Cards.GradeCriterion(ctx, key, f.Get("id"), op, by)
		default:
			err = store.ErrInput("Choose add, edit, move, delete or a grade.")
		}
		if id, _, ok := w.cardRef(r, key); err == nil && ok && u.CanDecide() {
			if node, place, hold := w.doneHold(r, id); hold { // the card waits for these grades in front of Done (fn-must M2): it looks again now, and is Done when every one has passed
				_, err = w.apply(r, u, contract.Command{Kind: "approve", Card: id, Node: node, Placement: place, Round: -1}, "")
			}
		}
	}
	w.afterAction(wr, r, u, key, err, "")
}

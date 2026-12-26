package work

import (
	"context"
	"net/http"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

// The closed cards of a project (PAR-41): the list behind the Backlog's "Closed N", and Close and Reopen.

type closedVM struct {
	store.ClosedCard
	When string
}

type closedListVM struct {
	Slug      string
	Cards     []closedVM
	CanReopen bool
}

func (w *W) closedCards(ctx context.Context, project, key string) ([]closedVM, error) {
	cards, err := store.ClosedCards(ctx, w.DB, project, key)
	if err != nil {
		return nil, err
	}
	var out []closedVM
	for _, c := range cards {
		out = append(out, closedVM{c, w.clock(c.At)})
	}
	return out, nil
}

func (w *W) closedPage(wr http.ResponseWriter, r *http.Request, u *core.User) {
	p, ok := w.project(r, r.PathValue("slug"))
	if !ok {
		notFound(wr)
		return
	}
	cards, err := w.closedCards(r.Context(), p.Slug, "")
	if err != nil {
		http.Error(wr, err.Error(), 500)
		return
	}
	crumbs := []core.Crumb{{Label: "Board", Href: "/board"}, {Label: p.Slug, Href: "/board/" + p.Slug}, {Label: "Closed"}}
	w.Core.Render(wr, r, u, 200, core.Page{Title: "Closed cards " + p.Slug, Crumbs: crumbs, Body: w.render("closed_page", closedListVM{p.Slug, cards, u.MoveRole() != ""})})
}

func (w *W) cardClose(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	if _, _, ok := w.cardRef(r, key); !ok {
		notFound(wr)
		return
	}
	r.ParseForm()
	f := r.PostForm
	err := w.Cards.Close(r.Context(), key, f.Get("why"), f.Get("into"), f.Get("note"), contract.ActorID(u.ID), u.MoveRole())
	w.afterAction(wr, r, u, key, err, "")
}

func (w *W) cardReopen(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	if _, _, ok := w.cardRef(r, key); !ok {
		notFound(wr)
		return
	}
	_, err := w.Cards.Reopen(r.Context(), key, contract.ActorID(u.ID), u.MoveRole())
	w.afterAction(wr, r, u, key, err, "") // the card page says when a parent now waits for it
}

// closeVM is the card page's closing part: ParentWaits for a subtask nothing has started; CanClose a card waiting in the Backlog; CloseOpen its form; Closed the closed card's reason, who and when; CanReopen for a viewer who may move cards.
type closeVM struct {
	CanClose, CloseOpen, CanReopen bool
	Closed                         *closedVM
	ParentWaits                    string
}

func (w *W) closeViews(ctx context.Context, u *core.User, cp *cardPage, state, stage, list string) error {
	if list != "closed" {
		cp.CanClose = state == "idle" && stage == "backlog" && u.MoveRole() != ""
		var err error
		cp.ParentWaits, err = store.WaitingParent(ctx, w.DB, cp.Key)
		cp.CanClose = cp.CanClose && cp.ParentWaits == "" // Close is refused then
		return err
	}
	closed, err := w.closedCards(ctx, "", cp.Key)
	if len(closed) == 1 {
		cp.Closed = &closed[0]
	}
	cp.CanStart, cp.CanReopen = false, u.MoveRole() != ""
	return err
}

// countClosed gives the Backlog column its closed cards, which have no tile: a board with only closed cards is not an empty one.
func (w *W) countClosed(ctx context.Context, project int64, vm *boardVM) error {
	var n int
	if err := w.DB.QueryRow(ctx, `SELECT count(*) FROM ao.cards WHERE project_id=$1 AND backlog_list='closed'`, project).Scan(&n); err != nil {
		return err
	}
	for i := range vm.Cols {
		if c := &vm.Cols[i]; c.Backlog && n > 0 {
			c.Closed, c.BoardEmpty = n, false
		}
	}
	return nil
}

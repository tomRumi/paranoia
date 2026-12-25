package projects

// The overview's box about who starts cards: the workflow's answer, the run's state, the owner's order and Pause or Resume (PAR-136).

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

type runAct struct{ At, Card, What string }

type runCard struct {
	Key, Title, State string
	Movable           bool
}

type runBox struct {
	Starts     bool // the workflow lets the deputy-owner start a card
	Moves      string
	State, Why string
	Next       string
	Paused     bool
	Resume     bool
	Order      []runCard
	Add        []runCard
	Acts       []runAct
}

func (s *S) runBox(ctx context.Context, project int64, slug string) (*runBox, error) {
	st, err := s.Runs.Read(ctx, project)
	if err != nil {
		return nil, err
	}
	b := &runBox{Starts: st.Stage != "", Moves: "/workflows/" + store.ProjectWorkflowSlug(slug) + "/moves?role=deputy-owner", Paused: st.Paused, Resume: st.Paused || st.Stopped != ""}
	b.State, b.Why = st.Words()
	if next, ok := st.Next(); ok {
		b.Next = next.Key + " " + next.Title
	}
	for _, c := range st.Order {
		word := map[string]string{"idle": "in the Backlog", "done": "Done"}[c.State]
		if word == "" {
			word = "in work"
		}
		b.Order = append(b.Order, runCard{c.Key, c.Title, word, c.State != "done"})
	}
	rows, err := s.DB.Query(ctx, `SELECT c.key, c.title FROM (SELECT p.prefix||'-'||c.no AS key, c.title, c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		WHERE c.project_id=$1 AND c.run_position IS NULL AND c.state='idle' AND c.stage_key='backlog') c ORDER BY c.no`, project)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c runCard
		if err := rows.Scan(&c.Key, &c.Title); err != nil {
			return nil, err
		}
		b.Add = append(b.Add, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.DB.Query(ctx, `SELECT to_char(h.at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI'), coalesce(p.prefix||'-'||c.no,''), h.summary FROM ao.history h
		JOIN ao.actors a ON a.id=h.actor_id AND a.name='deputy-owner' LEFT JOIN ao.cards c ON c.id=h.card_id LEFT JOIN ao.projects p ON p.id=c.project_id
		WHERE h.project_id=$1 AND h.kind IN ('card','config') ORDER BY h.id DESC LIMIT 3`, project)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var a runAct
		if err := rows.Scan(&a.At, &a.Card, &a.What); err != nil {
			return nil, err
		}
		b.Acts = append(b.Acts, a)
	}
	return b, rows.Err()
}

// reorder is the order after one press; a Done card leaves it, an order cannot hold one.
func reorder(order []runCard, do, key string) []string {
	var keys []string
	for _, c := range order {
		if c.Movable {
			keys = append(keys, c.Key)
		}
	}
	i := slices.Index(keys, key)
	switch {
	case do == "add":
		keys = append(keys, key)
	case i < 0:
	case do == "remove":
		keys = slices.Delete(keys, i, i+1)
	case do == "up" && i > 0:
		keys[i-1], keys[i] = keys[i], keys[i-1]
	case do == "down" && i < len(keys)-1:
		keys[i+1], keys[i] = keys[i], keys[i+1]
	}
	return keys
}

// runSave is the box's buttons: Pause, Resume and the order. The owner's only, from this site.
func (s *S) runSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() || !core.SameOrigin(r) {
		http.Error(w, "Only the owner can pause the deputy-owner or order cards, from this site.", http.StatusForbidden)
		return
	}
	ctx, slug := r.Context(), r.PathValue("slug")
	h, err := store.ProjectHeadOf(ctx, s.DB, slug)
	if err != nil || h.Kind == "system" {
		http.NotFound(w, r)
		return
	}
	do, key, by := r.PostFormValue("do"), r.PostFormValue("card"), contract.ActorID(u.ID)
	switch do {
	case "pause":
		err = s.Runs.Pause(ctx, h.ID, by)
	case "resume":
		err = s.Runs.Resume(ctx, h.ID, by)
	case "add", "remove", "up", "down":
		var b *runBox
		if b, err = s.runBox(ctx, h.ID, slug); err == nil {
			err = s.Runs.SaveOrder(ctx, h.ID, reorder(b.Order, do, key), by)
		}
	default:
		http.Error(w, "Unknown button.", http.StatusBadRequest)
		return
	}
	var ref contract.Refusal
	if errors.As(err, &ref) {
		s.showProject(w, r, u, http.StatusConflict, slug, map[string]any{"RunRefusal": ref.Error()})
		return
	} else if err != nil {
		http.Error(w, "The database did not answer; nothing was changed.", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, "/projects/"+slug+"#runs", http.StatusSeeOther)
}

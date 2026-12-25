package setup

import (
	"context"
	"net/http"
	"strconv"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

// projectTag is one row of the Tags box: the name and how many cards have it.
type projectTag struct {
	store.Tag
	Cards int
}

func (s *S) projectTags(ctx context.Context, slug string) ([]projectTag, error) {
	rows, err := s.DB.Query(ctx, `SELECT t.id, t.name, t.colour::int, (SELECT count(*) FROM ao.card_tags ct WHERE ct.tag_id=t.id) FROM ao.tags t JOIN ao.projects p ON p.id=t.project_id WHERE p.slug=$1 ORDER BY lower(t.name)`, slug)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []projectTag
	for rows.Next() {
		var t projectTag
		if err := rows.Scan(&t.ID, &t.Name, &t.Colour, &t.Cards); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// tagSave renames a tag of the project, or (action=delete) takes it off every card and removes it; the page asked first.
func (s *S) tagSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	slug := r.PathValue("slug")
	var project int64
	if err := s.DB.QueryRow(r.Context(), `SELECT id FROM ao.projects WHERE slug=$1`, slug).Scan(&project); err != nil {
		http.NotFound(w, r)
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	cards := &store.Cards{DB: s.DB}
	var err error
	if r.PostForm.Get("action") == "delete" {
		err = cards.DeleteTag(r.Context(), project, id, contract.ActorID(u.ID))
	} else {
		err = cards.RenameTag(r.Context(), project, id, r.PostForm.Get("name"), contract.ActorID(u.ID))
	}
	s.after(w, r, u, err, 0, "/projects/"+slug+"/settings", s.showProjSettings)
}

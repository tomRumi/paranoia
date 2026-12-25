package render

import (
	"context"
	"fmt"
	"strings"

	"agent_orchestrator/pkg/store"
)

// tagLines is the card's tags and the names its project has, so an agent that files a card uses the same words. The names are capped; a capped list names the file that holds all of them.
func (r *Renderer) tagLines(ctx context.Context, b *strings.Builder, card int64, w wholes) error {
	const maxNames = 40
	of, err := store.TagsOf(ctx, r.Pool, []int64{card})
	if err != nil {
		return err
	}
	var project int64
	if err := r.Pool.QueryRow(ctx, `SELECT project_id FROM ao.cards WHERE id=$1`, card).Scan(&project); err != nil {
		return err
	}
	all, err := store.ProjectTags(ctx, r.Pool, project)
	if err != nil || len(all) == 0 {
		return err
	}
	if len(of[card]) > 0 {
		fmt.Fprintf(b, "Tags of this card: %s\n", strings.Join(store.TagNames(of[card]), ", "))
	}
	names := store.TagNames(all)
	more := ""
	if len(names) > maxNames {
		more = fmt.Sprintf(" (and %d more) ... (cut; whole text: %s)", len(names)-maxNames, w.all("tags-all.md", names))
		names = names[:maxNames]
	}
	fmt.Fprintf(b, "Tag names of this project: %s%s\n\n", strings.Join(names, ", "), more)
	return nil
}

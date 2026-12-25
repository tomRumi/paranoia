package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/contract"
)

// MaxTag is the longest tag name, in characters (migration 0755 holds the same).
const MaxTag = 40

// Tag is one tag name of a project; Colour is the number of its --tag-N token.
type Tag struct {
	ID     int64
	Name   string
	Colour int
}

// CleanTag is a name as it is stored: one line, single spaces, no control or invisible formatting characters (names go into history.md and tool answers).
func CleanTag(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r) || unicode.IsControl(r):
			return ' '
		case unicode.Is(unicode.Cf, r) || r == utf8.RuneError:
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func checkTag(name string) error {
	if utf8.RuneCountInString(name) > MaxTag {
		return ErrInput(fmt.Sprintf("A tag name has at most %d characters.", MaxTag))
	}
	if strings.Contains(name, ",") {
		return ErrInput("A tag name has no comma.")
	}
	return nil
}

// CleanTags cleans the names, leaves out empty ones and second spellings, and sorts them by their lower case (two writers then make new names in one order).
func CleanTags(names []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		n = CleanTag(n)
		if n == "" || seen[strings.ToLower(n)] {
			continue
		}
		if err := checkTag(n); err != nil {
			return nil, err
		}
		seen[strings.ToLower(n)] = true
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return out, nil
}

func scanTags(rows pgx.Rows, err error) ([]Tag, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Tag])
}

// ProjectTags is every tag name of a project, by name.
func ProjectTags(ctx context.Context, q Querier, project int64) ([]Tag, error) {
	return scanTags(q.Query(ctx, `SELECT id, name, colour::int FROM ao.tags WHERE project_id=$1 ORDER BY lower(name)`, project))
}

// TagsOf is the tags of each of the cards, by name, read in one query.
func TagsOf(ctx context.Context, q Querier, cards []int64) (map[int64][]Tag, error) {
	rows, err := q.Query(ctx, `SELECT ct.card_id, t.id, t.name, t.colour::int FROM ao.card_tags ct JOIN ao.tags t ON t.id=ct.tag_id WHERE ct.card_id = ANY($1) ORDER BY lower(t.name)`, cards)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]Tag{}
	for rows.Next() {
		var card int64
		var t Tag
		if err := rows.Scan(&card, &t.ID, &t.Name, &t.Colour); err != nil {
			return nil, err
		}
		out[card] = append(out[card], t)
	}
	return out, rows.Err()
}

// TagNames are the names of the tags, in their order.
func TagNames(tags []Tag) []string {
	out := make([]string, len(tags))
	for i, t := range tags {
		out[i] = t.Name
	}
	return out
}

// tagCard is the one place a card's tags are written, inside the caller's transaction, for every way a card is made or edited. It locks the card, makes the names its project does not have
// yet, puts `add` on the card and takes `remove` (ids) off it; with replace, `add` is the whole list. What changed is one history row naming the writer; no change, no row.
func tagCard(ctx context.Context, tx pgx.Tx, card int64, w Writer, add []string, remove []int64, replace bool) error {
	add, err := CleanTags(add)
	if err != nil {
		return err
	}
	var project int64
	if err := tx.QueryRow(ctx, `SELECT project_id FROM ao.cards WHERE id=$1 FOR UPDATE`, card).Scan(&project); err != nil {
		return err
	}
	of, err := TagsOf(ctx, tx, []int64{card})
	if err != nil {
		return err
	}
	on := map[int64]Tag{}
	for _, t := range of[card] {
		on[t.ID] = t
	}
	keep := map[int64]bool{}
	var added, removed []string
	for _, name := range add {
		var t Tag
		// DO NOTHING, then read: the broker's role may not update, and a second writer of the same name waits for the first and then finds it
		if _, err := tx.Exec(ctx, `INSERT INTO ao.tags(project_id,name,colour) VALUES ($1,$2,(SELECT c FROM generate_series(1,8) c LEFT JOIN ao.tags t ON t.project_id=$1 AND t.colour=c GROUP BY c ORDER BY count(t.id), c LIMIT 1)) ON CONFLICT DO NOTHING`, project, name); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT id, name FROM ao.tags WHERE project_id=$1 AND lower(name)=lower($2)`, project, name).Scan(&t.ID, &t.Name); err != nil {
			return err
		}
		keep[t.ID] = true
		if _, ok := on[t.ID]; ok {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ao.card_tags(card_id,tag_id,project_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, card, t.ID, project); err != nil {
			return err
		}
		added = append(added, t.Name)
	}
	if replace {
		for id := range on {
			if !keep[id] {
				remove = append(remove, id)
			}
		}
	}
	for _, t := range of[card] {
		if slices.Contains(remove, t.ID) {
			if _, err := tx.Exec(ctx, `DELETE FROM ao.card_tags WHERE card_id=$1 AND tag_id=$2`, card, t.ID); err != nil {
				return err
			}
			removed = append(removed, t.Name)
		}
	}
	var said []string
	if len(added) > 0 {
		said = append(said, "added "+tagWords(added))
	}
	if len(removed) > 0 {
		said = append(said, "removed "+tagWords(removed))
	}
	if said == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.cards SET updated_at=now() WHERE id=$1`, card); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,run_id,summary) VALUES ($1,$2,'card.tags_edited',$3,$4,NULLIF($5,0),$6)`,
		w.Actor, w.Kind, project, card, w.RunID, strings.Join(said, "; "))
	return err
}

func tagWords(names []string) string {
	if len(names) == 1 {
		return "the tag " + names[0]
	}
	return "the tags " + strings.Join(names, ", ")
}

// AddTags puts the named tags on a card, inside the caller's transaction (how a card is made with tags).
func AddTags(ctx context.Context, tx pgx.Tx, card int64, w Writer, names []string) error {
	if len(names) == 0 {
		return nil
	}
	return tagCard(ctx, tx, card, w, names, nil, false)
}

// ChangeTags is the card page's write: put one name on a card (add) or take one tag off it (remove). It never replaces the list, so an old tab undoes nothing another writer did.
func (s *Cards) ChangeTags(ctx context.Context, key, add string, remove int64, by contract.ActorID) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	id, _, err := s.cardID(ctx, tx, key)
	if err != nil {
		return err
	}
	var adds []string
	if CleanTag(add) != "" {
		adds = []string{add}
	}
	var removes []int64
	if remove != 0 {
		removes = []int64{remove}
	}
	if err := tagCard(ctx, tx, id, Writer{Actor: int64(by), Kind: "card"}, adds, removes, false); err != nil {
		return err
	}
	return Words(tx.Commit(ctx))
}

// RenameTag renames a tag of a project on every card that has it. A name another tag of the project has is refused; another letter case of its own is a rename.
func (s *Cards) RenameTag(ctx context.Context, project, id int64, name string, by contract.ActorID) error {
	name = CleanTag(name)
	if name == "" {
		return ErrInput("A tag needs a name.")
	}
	if err := checkTag(name); err != nil {
		return err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var old string
	if err := tx.QueryRow(ctx, `SELECT name FROM ao.tags WHERE id=$1 AND project_id=$2 FOR UPDATE`, id, project).Scan(&old); errors.Is(err, pgx.ErrNoRows) {
		return ErrInput("That tag no longer exists.")
	} else if err != nil {
		return err
	}
	if old == name {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.tags SET name=$2 WHERE id=$1`, id, name); err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return ErrInput("This project already has a tag " + name + ".")
		}
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,summary) VALUES ($1,'config','project.tag_renamed',$2,$3)`, int64(by), project, "renamed the tag "+old+" to "+name); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteTag removes a tag of a project from all its cards. The history row names the cards that had it, so a mistake can be repaired by hand.
func (s *Cards) DeleteTag(ctx context.Context, project, id int64, by contract.ActorID) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM ao.tags WHERE id=$1 AND project_id=$2 FOR UPDATE`, id, project).Scan(&name); errors.Is(err, pgx.ErrNoRows) {
		return ErrInput("That tag no longer exists.")
	} else if err != nil {
		return err
	}
	var cards string
	if err := tx.QueryRow(ctx, `SELECT coalesce(string_agg(p.prefix||'-'||c.no, ', ' ORDER BY c.no),'') FROM ao.card_tags ct JOIN ao.cards c ON c.id=ct.card_id JOIN ao.projects p ON p.id=c.project_id WHERE ct.tag_id=$1`, id).Scan(&cards); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM ao.tags WHERE id=$1`, id); err != nil {
		return err
	}
	said := "deleted the tag " + name + "; no card had it"
	if cards != "" {
		said = "deleted the tag " + name + " from " + cards
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,summary) VALUES ($1,'config','project.tag_deleted',$2,$3)`, int64(by), project, said); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

package store

// A card's acceptance criteria: one row of ao.card_criteria each (migration 0712). The scope stays free text; these are the rows a checker grades and the engine reads to decide Done
// (pkg/engine/transition.go, stageTick). The owner (Cards methods below) and the broker's tools (the tx functions, run in the broker's own transaction) write the same rows through the same
// functions, and EVERY change of a row (add, edit, delete, grade, restore) writes one ao.history row in the same transaction: the history pattern the scope already uses (card.scope_edited keeps
// the text it replaced in "before", the new in "after", attributed to the writer and the run). Here before and after are the whole row as JSON (null before = the row was added, null after =
// it was deleted), so any earlier version of a row, a deleted one too, can be restored (RestoreCriterion) from the history, and history is never updated or deleted.

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
)

// Criterion is one row. Passed nil = not tested. SetBy is the owner's login, or "R-<run id>" when a run graded it. Changed: the row was graded and its text has been edited since (migration 0714:
// the grade's own text, graded_text, differs from the text), so it is not tested again yet.
type Criterion struct {
	ID      string
	Ordinal int
	Text    string
	Passed  *bool
	SetBy   string
	SetAt   *time.Time
	Changed bool
}

// RunRef is the SetBy text of a run's grade, and RunOf reads it back: the card page links such a grade to the run's page.
func RunRef(run int64) string { return "R-" + strconv.FormatInt(run, 10) }
func RunOf(setBy string) (int64, bool) {
	if !strings.HasPrefix(setBy, "R-") {
		return 0, false
	}
	n, err := strconv.ParseInt(setBy[2:], 10, 64)
	return n, err == nil
}

type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Criteria lists a card's criteria in the owner's order.
func Criteria(ctx context.Context, q queryer, card int64) ([]Criterion, error) {
	rows, err := q.Query(ctx, `SELECT id, ordinal, text, passed, coalesce(set_by,''), set_at, passed IS NULL AND graded_text IS NOT NULL AND graded_text<>text FROM ao.card_criteria WHERE card=$1 ORDER BY ordinal, id`, card)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Criterion
	for rows.Next() {
		var c Criterion
		if err := rows.Scan(&c.ID, &c.Ordinal, &c.Text, &c.Passed, &c.SetBy, &c.SetAt, &c.Changed); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// idsOf says which criteria a card has, for a refusal that names them.
func idsOf(ctx context.Context, tx pgx.Tx, card int64) string {
	cs, _ := Criteria(ctx, tx, card)
	if len(cs) == 0 {
		return "it has none"
	}
	var ids []string
	for _, c := range cs {
		ids = append(ids, c.ID)
	}
	return "its criteria are " + strings.Join(ids, ", ")
}

// Writer says who makes a change: the history row's actor, its kind ("card" for a person, "run" for an agent's run, which then names its RunID).
type Writer struct {
	Actor int64
	Kind  string
	RunID int64
}

const criterionSQL = `SELECT to_jsonb(k) - 'card' FROM ao.card_criteria k WHERE card=$1 AND id=$2`

// rowJSON is the row as it is now (nil when there is none): one version of it.
func rowJSON(ctx context.Context, tx pgx.Tx, card int64, id string) ([]byte, error) {
	var raw []byte
	err := tx.QueryRow(ctx, criterionSQL, card, id).Scan(&raw)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return raw, err
}

// change runs one write to a row and records the version it replaced and the one it made, in the caller's transaction.
func change(ctx context.Context, tx pgx.Tx, card int64, w Writer, id, summary string, write func() error) error {
	before, err := rowJSON(ctx, tx, card, id)
	if err != nil {
		return err
	}
	if err := write(); err != nil {
		return err
	}
	after, err := rowJSON(ctx, tx, card, id)
	if err != nil {
		return err
	}
	var b, a any // nil is SQL NULL
	if before != nil {
		b = before
	}
	if after != nil {
		a = after
	}
	_, err = tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,run_id,summary,before,after) SELECT $1,$2,'card.criteria_edited',project_id,id,NULLIF($3,0),$4,$5::jsonb,$6::jsonb FROM ao.cards WHERE id=$7`,
		w.Actor, w.Kind, w.RunID, summary, b, a, card)
	return err
}

// AddCriterion appends a criterion to the card and returns its id. The id is the next of the card's own count (cards.criteria_seq), so an id is never given twice, even after a delete. The card row is
// locked by that count, so two adds at once get two ids and two places.
func AddCriterion(ctx context.Context, tx pgx.Tx, card int64, w Writer, text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", ErrInput("A criterion needs its text: one property that pass or fail can decide.")
	}
	var n int
	if err := tx.QueryRow(ctx, `UPDATE ao.cards SET criteria_seq=criteria_seq+1 WHERE id=$1 RETURNING criteria_seq`, card).Scan(&n); err != nil {
		return "", err
	}
	id := fmt.Sprintf("A%d", n)
	return id, change(ctx, tx, card, w, id, "added criterion "+id, func() error {
		_, err := tx.Exec(ctx, `INSERT INTO ao.card_criteria(card, id, ordinal, text) VALUES ($1,$2,(SELECT coalesce(max(ordinal),0)+1 FROM ao.card_criteria WHERE card=$1),$3)`, card, id, text)
		return err
	})
}

func noSuch(ctx context.Context, tx pgx.Tx, card int64, id string) error {
	return ErrInput(fmt.Sprintf("This card has no criterion %q; %s.", id, idsOf(ctx, tx, card)))
}

// EditCriterion changes a criterion's text. A grade was given to the old words, so a changed text is not tested again until someone grades it (passed, set_by and set_at are cleared; graded_text
// keeps the words the grade was for, so the page can say "changed since graded").
func EditCriterion(ctx context.Context, tx pgx.Tx, card int64, w Writer, id, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return ErrInput("A criterion needs its text: one property that pass or fail can decide.")
	}
	return change(ctx, tx, card, w, id, "edited criterion "+id, func() error {
		tag, err := tx.Exec(ctx, `UPDATE ao.card_criteria SET text=$3, passed=CASE WHEN text=$3 THEN passed END, set_by=CASE WHEN text=$3 THEN set_by END, set_at=CASE WHEN text=$3 THEN set_at END WHERE card=$1 AND id=$2`, card, id, text)
		if err == nil && tag.RowsAffected() == 0 {
			err = noSuch(ctx, tx, card, id)
		}
		return err
	})
}

// GradeCriterion sets (passed true or false) or clears (nil) a criterion's grade, with who set it (set_by: the owner's login or the run's R-<id>) and when. The latest grade wins.
func GradeCriterion(ctx context.Context, tx pgx.Tx, card int64, w Writer, id string, passed *bool, by string) error {
	word := "cleared"
	var setBy any
	if passed != nil {
		word, setBy = map[bool]string{true: "pass", false: "fail"}[*passed], by
	}
	return change(ctx, tx, card, w, id, fmt.Sprintf("graded criterion %s: %s", id, word), func() error {
		tag, err := tx.Exec(ctx, `UPDATE ao.card_criteria SET passed=$3, set_by=$4, set_at=CASE WHEN $3::boolean IS NULL THEN NULL ELSE now() END, graded_text=CASE WHEN $3::boolean IS NULL THEN NULL ELSE text END WHERE card=$1 AND id=$2`, card, id, passed, setBy)
		if err == nil && tag.RowsAffected() == 0 {
			err = noSuch(ctx, tx, card, id)
		}
		return err
	})
}

// DeleteCriterion removes a row; its last version stays in the history and can be restored. The id is not given out again.
func DeleteCriterion(ctx context.Context, tx pgx.Tx, card int64, w Writer, id string) error {
	return change(ctx, tx, card, w, id, "deleted criterion "+id, func() error {
		tag, err := tx.Exec(ctx, `DELETE FROM ao.card_criteria WHERE card=$1 AND id=$2`, card, id)
		if err == nil && tag.RowsAffected() == 0 {
			err = noSuch(ctx, tx, card, id)
		}
		return err
	})
}

// restoreRow is a version as the history keeps it.
type restoreRow struct {
	ID         string     `json:"id"`
	Text       string     `json:"text"`
	Passed     *bool      `json:"passed"`
	SetBy      *string    `json:"set_by"`
	SetAt      *time.Time `json:"set_at"`
	GradedText *string    `json:"graded_text"` // absent in a version written before migration 0714: then the version's own text when it has a grade
}

// RestoreCriterion puts a row back to the version a history row replaced (its "before"): the text and the grade with who set it and when. A row that was deleted comes back at the end of the table,
// with its id. The restore is itself a change, so it has its own history row and can be undone the same way.
func RestoreCriterion(ctx context.Context, tx pgx.Tx, card int64, w Writer, version int64) error {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT before FROM ao.history WHERE id=$1 AND card_id=$2 AND action='card.criteria_edited'`, version, card).Scan(&raw)
	if err == pgx.ErrNoRows {
		return ErrInput("That version is not one of this card's criteria.")
	} else if err != nil {
		return err
	}
	if raw == nil {
		return ErrInput("That change added the criterion: there is no earlier version to restore.")
	}
	var v restoreRow
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	if v.GradedText == nil && v.Passed != nil {
		v.GradedText = &v.Text
	}
	return change(ctx, tx, card, w, v.ID, "restored criterion "+v.ID, func() error {
		tag, err := tx.Exec(ctx, `UPDATE ao.card_criteria SET text=$3, passed=$4, set_by=$5, set_at=$6, graded_text=$7 WHERE card=$1 AND id=$2`, card, v.ID, v.Text, v.Passed, v.SetBy, v.SetAt, v.GradedText)
		if err == nil && tag.RowsAffected() == 0 {
			_, err = tx.Exec(ctx, `INSERT INTO ao.card_criteria(card, id, ordinal, text, passed, set_by, set_at, graded_text) VALUES ($1,$2,(SELECT coalesce(max(ordinal),0)+1 FROM ao.card_criteria WHERE card=$1),$3,$4,$5,$6,$7)`, card, v.ID, v.Text, v.Passed, v.SetBy, v.SetAt, v.GradedText)
		}
		return err
	})
}

// Version is one earlier state of a criterion, as the card page lists it: the history row that replaced it, who made that change and when, and the row as it was.
type Version struct {
	HistoryID int64
	By        string
	At        time.Time
	Summary   string
	Row       restoreRow
	Live      bool // the criterion exists now (else it was deleted)
}

// Versions lists the earlier versions of a card's criteria, newest first: every history row that replaced a row (it has a "before").
func Versions(ctx context.Context, q queryer, card int64) ([]Version, error) {
	rows, err := q.Query(ctx, `SELECT h.id, a.name, h.at, h.summary, h.before, EXISTS (SELECT 1 FROM ao.card_criteria k WHERE k.card=h.card_id AND k.id=h.before->>'id')
		FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.card_id=$1 AND h.action='card.criteria_edited' AND h.before IS NOT NULL ORDER BY h.id DESC`, card)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Version
	for rows.Next() {
		var v Version
		var raw []byte
		if err := rows.Scan(&v.HistoryID, &v.By, &v.At, &v.Summary, &raw, &v.Live); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &v.Row); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ---- the owner's edits, by card key

func (s *Cards) criteriaTx(ctx context.Context, key string, by contract.ActorID, do func(tx pgx.Tx, card int64, w Writer) error) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	card, _, err := s.cardID(ctx, tx, key)
	if err != nil {
		return err
	}
	if err := do(tx, card, Writer{Actor: int64(by), Kind: "card"}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Cards) AddCriterion(ctx context.Context, key, text string, by contract.ActorID) error {
	return s.criteriaTx(ctx, key, by, func(tx pgx.Tx, card int64, w Writer) error {
		_, err := AddCriterion(ctx, tx, card, w, text)
		return err
	})
}

func (s *Cards) EditCriterion(ctx context.Context, key, id, text string, by contract.ActorID) error {
	return s.criteriaTx(ctx, key, by, func(tx pgx.Tx, card int64, w Writer) error { return EditCriterion(ctx, tx, card, w, id, text) })
}

// GradeCriterion is the owner's hand: state is "pass", "fail" or "clear" (back to not tested).
func (s *Cards) GradeCriterion(ctx context.Context, key, id, state string, by contract.ActorID) error {
	var passed *bool
	switch state {
	case "pass", "fail":
		b := state == "pass"
		passed = &b
	case "clear":
	default:
		return ErrInput("A grade is pass, fail or clear.")
	}
	return s.criteriaTx(ctx, key, by, func(tx pgx.Tx, card int64, w Writer) error {
		var login string
		if err := tx.QueryRow(ctx, `SELECT name FROM ao.actors WHERE id=$1`, int64(by)).Scan(&login); err != nil {
			return err
		}
		return GradeCriterion(ctx, tx, card, w, id, passed, login)
	})
}

func (s *Cards) DeleteCriterion(ctx context.Context, key, id string, by contract.ActorID) error {
	return s.criteriaTx(ctx, key, by, func(tx pgx.Tx, card int64, w Writer) error { return DeleteCriterion(ctx, tx, card, w, id) })
}

func (s *Cards) RestoreCriterion(ctx context.Context, key string, version int64, by contract.ActorID) error {
	return s.criteriaTx(ctx, key, by, func(tx pgx.Tx, card int64, w Writer) error { return RestoreCriterion(ctx, tx, card, w, version) })
}

// MoveCriterion moves a row one place up or down (dir "up" or "down"); the places are renumbered 1..n. The order is not a version of a row, so it has a plain history row.
func (s *Cards) MoveCriterion(ctx context.Context, key, id, dir string, by contract.ActorID) error {
	return s.criteriaTx(ctx, key, by, func(tx pgx.Tx, card int64, w Writer) error {
		cs, err := Criteria(ctx, tx, card)
		if err != nil {
			return err
		}
		at := -1
		for i, c := range cs {
			if c.ID == id {
				at = i
			}
		}
		if at < 0 {
			return noSuch(ctx, tx, card, id)
		}
		to := at - 1
		if dir == "down" {
			to = at + 1
		}
		if to < 0 || to >= len(cs) {
			return ErrInput("It is already there.")
		}
		cs[at], cs[to] = cs[to], cs[at]
		for i, c := range cs {
			if _, err := tx.Exec(ctx, `UPDATE ao.card_criteria SET ordinal=$3 WHERE card=$1 AND id=$2`, card, c.ID, i+1); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) SELECT $1,'card','card.criteria_moved',project_id,id,$3 FROM ao.cards WHERE id=$2`, w.Actor, card, "moved criterion "+id+" "+dir)
		return err
	})
}

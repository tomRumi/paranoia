package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
)

// Closing a Backlog card (PAR-41): the third Backlog list, "closed". A closed card is off the board, cannot be started and never counts as Done; Reopen puts it in Keep for later.

// The reasons a card is closed for.
const (
	CloseElsewhere = "elsewhere"
	CloseUnwanted  = "unwanted"
	CloseMerged    = "merged"
)

// MaxCloseNote is the longest note, in characters, a close may carry.
const MaxCloseNote = 2000

// Closing is why a closed card was closed, by whom and when (the card's newest card.closed history row).
type Closing struct {
	Why  string    `json:"why"`
	Into string    `json:"into,omitempty"` // merged: the other card's key
	Note string    `json:"note,omitempty"`
	By   string    `json:"-"`
	At   time.Time `json:"-"`
}

// Words is the reason in words.
func (c Closing) Words() string {
	switch c.Why {
	case CloseElsewhere:
		return "done elsewhere"
	case CloseUnwanted:
		return "no longer wanted"
	case CloseMerged:
		return "merged into " + c.Into
	}
	return c.Why
}

// newClosing checks the reason a card is closed for, the merge target's key and the note.
func newClosing(why, into, note string) (Closing, error) {
	c := Closing{Why: why, Into: strings.ToUpper(strings.TrimSpace(into)), Note: strings.TrimSpace(note)}
	switch why {
	case CloseElsewhere, CloseUnwanted:
		c.Into = ""
	case CloseMerged:
		if c.Into == "" {
			return c, ErrInput("Name the card this one is merged into.")
		}
	default:
		return c, ErrInput("Choose why the card is closed: done elsewhere, no longer wanted, or merged into another card.")
	}
	if utf8.RuneCountInString(c.Note) > MaxCloseNote {
		return c, ErrInput(fmt.Sprintf("The note is longer than %d characters.", MaxCloseNote))
	}
	return c, nil
}

// checkMergeTarget refuses a merge into the card itself, into no card or into a closed one.
func checkMergeTarget(ctx context.Context, tx pgx.Tx, key, into string) error {
	if into == key {
		return ErrInput("A card cannot be merged into itself.")
	}
	var list string
	err := tx.QueryRow(ctx, `SELECT c.backlog_list FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1`, into).Scan(&list)
	switch {
	case err == pgx.ErrNoRows:
		return ErrInput("There is no card " + into + ".")
	case err != nil:
		return err
	case list == "closed":
		return ErrInput(into + " is closed itself. Name an open card.")
	}
	return nil
}

// lockForClose locks the card, its parent and its merge target before anything is checked: two cards merged into each other at once would otherwise both pass.
// Id order is the engine's order too (a parent is older than its subtasks). It returns the parent's key and state, both empty without one.
func lockForClose(ctx context.Context, tx pgx.Tx, key, into string) (parent, state string, err error) {
	if _, err := tx.Exec(ctx, `WITH k AS (SELECT c.id, c.parent_card_id, p.prefix||'-'||c.no AS key FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no IN ($1,$2))
		SELECT id FROM ao.cards WHERE id IN (SELECT id FROM k UNION SELECT parent_card_id FROM k WHERE key=$1) ORDER BY id FOR UPDATE`, key, into); err != nil {
		return "", "", err
	}
	err = tx.QueryRow(ctx, `SELECT p.prefix||'-'||f.no, f.state FROM ao.cards c JOIN ao.projects cp ON cp.id=c.project_id JOIN ao.cards f ON f.id=c.parent_card_id JOIN ao.projects p ON p.id=f.project_id WHERE cp.prefix||'-'||c.no=$1`, key).Scan(&parent, &state)
	if err == pgx.ErrNoRows {
		err = nil
	}
	return parent, state, err
}

// WaitingParent is the key of the parent that waits for this card while nothing has started it, "" otherwise: nothing starts such a subtask by itself.
func WaitingParent(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, key string) (string, error) {
	var parent string
	err := q.QueryRow(ctx, `SELECT p.prefix||'-'||f.no FROM ao.cards c JOIN ao.projects cp ON cp.id=c.project_id JOIN ao.cards f ON f.id=c.parent_card_id JOIN ao.projects p ON p.id=f.project_id
		WHERE cp.prefix||'-'||c.no=$1 AND f.state='waiting_children' AND c.stage_key='backlog' AND c.state='idle' AND c.backlog_list<>'closed'`, key).Scan(&parent)
	if err == pgx.ErrNoRows {
		err = nil
	}
	return parent, err
}

// takeBackStart withdraws the unanswered "Start X next?" of a card: closing answers it.
func takeBackStart(ctx context.Context, tx pgx.Tx, card int64) error {
	_, err := tx.Exec(ctx, `WITH d AS (UPDATE ao.decisions SET status='superseded' WHERE card_id=$1 AND status='waiting'
			AND id IN (SELECT decision_id FROM ao.deputy_wakes WHERE card_id=$1 AND kind='prepare') RETURNING id)
		UPDATE ao.inbox_items SET status='resolved', resolved_at=now(), unread=false, answer='the card was closed' WHERE status='open' AND decision_id IN (SELECT id FROM d)`, card)
	return err
}

// Close moves an idle Backlog card to the closed list and out of the deputy-owner's order. It is refused while the card has something open in the Inbox, or while a parent waits for it as its subtask.
func (s *Cards) Close(ctx context.Context, key, why, into, note string, by contract.ActorID, role string) error {
	if role == "" {
		return contract.Refuse(403, "you may not change cards")
	}
	c, err := newClosing(why, into, note)
	if err != nil {
		return err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	parent, parentState, err := lockForClose(ctx, tx, key, c.Into)
	if err != nil {
		return err
	}
	id, project, err := s.cardID(ctx, tx, key)
	if err != nil {
		return err
	}
	if err := takeBackStart(ctx, tx, id); err != nil { // a refusal below rolls it back
		return err
	}
	var stage, state, list string
	var open bool
	if err := tx.QueryRow(ctx, `SELECT stage_key, state, backlog_list, EXISTS (SELECT 1 FROM ao.inbox_items i WHERE i.card_id=c.id AND i.status='open' AND i.kind<>'notice') FROM ao.cards c WHERE c.id=$1`, id).Scan(&stage, &state, &list, &open); err != nil {
		return err
	}
	switch {
	case stage != "backlog" || state != "idle":
		return contract.Refuse(409, "Only a card waiting in the backlog can be closed: %s is in a stage.", key)
	case list == "closed":
		return contract.Refuse(409, "%s is closed already.", key)
	case open:
		return contract.Refuse(409, "%s has something open in the Inbox. Answer or dismiss it first.", key)
	case parentState == "waiting_children":
		return contract.Refuse(409, "%s is a subtask that %s is waiting for, so it cannot be closed.", key, parent)
	}
	if c.Why == CloseMerged {
		if err := checkMergeTarget(ctx, tx, key, c.Into); err != nil {
			return err
		}
	}
	after, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.cards SET backlog_list='closed', run_position=NULL, updated_at=now() WHERE id=$1`, id); err != nil {
		return err
	}
	summary := "closed the card: " + c.Words()
	if c.Note != "" {
		summary += ". " + c.Note
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary,after) VALUES ($1,'card','card.closed',$2,$3,$4,$5)`, int64(by), project, id, summary, after); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Reopen puts a closed card into Keep for later. It returns the key of a parent that now waits for the card (WaitingParent), "" otherwise.
func (s *Cards) Reopen(ctx context.Context, key string, by contract.ActorID, role string) (string, error) {
	if role == "" {
		return "", contract.Refuse(403, "you may not change cards")
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	id, project, err := s.cardID(ctx, tx, key)
	if err != nil {
		return "", err
	}
	ct, err := tx.Exec(ctx, `UPDATE ao.cards SET backlog_list='later', updated_at=now() WHERE id=$1 AND backlog_list='closed'`, id)
	if err != nil {
		return "", err
	}
	if ct.RowsAffected() == 0 {
		return "", contract.Refuse(409, "%s is not closed.", key)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) VALUES ($1,'card','card.reopened',$2,$3,'reopened the card into Keep for later')`, int64(by), project, id); err != nil {
		return "", err
	}
	parent, err := WaitingParent(ctx, tx, key)
	if err != nil {
		return "", err
	}
	return parent, tx.Commit(ctx)
}

// ClosedCard is one row of a project's closed list.
type ClosedCard struct {
	Key, Title string
	Closing
}

// ClosedCards lists a project's closed cards, the newest closing first; with a key, only that card (none when it is not closed).
func ClosedCards(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, project, key string) ([]ClosedCard, error) {
	rows, err := q.Query(ctx, `SELECT p.prefix||'-'||c.no, c.title, h.after, a.name, h.at FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		JOIN LATERAL (SELECT id, actor_id, at, after FROM ao.history WHERE card_id=c.id AND action='card.closed' ORDER BY id DESC LIMIT 1) h ON true
		JOIN ao.actors a ON a.id=h.actor_id
		WHERE c.backlog_list='closed' AND ($1='' OR p.slug=$1) AND ($2='' OR p.prefix||'-'||c.no=$2) ORDER BY h.id DESC`, project, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ClosedCard
	for rows.Next() {
		var c ClosedCard
		var after []byte
		if err := rows.Scan(&c.Key, &c.Title, &after, &c.By, &c.At); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(after, &c.Closing); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

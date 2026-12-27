package chat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/richtext"
	"agent_orchestrator/pkg/store"
)

// ErrSchedule is a session a schedule made: the schedule owns it, so no person renames, stops, ends or deletes it.
var ErrSchedule = errors.New("this session belongs to a schedule, which owns it: it cannot be renamed, stopped, ended or deleted")

// ErrLook is the session of a look at alerts: read only, and nobody writes into it, or the deputy-owner's run would be somebody's typed turn.
var ErrLook = errors.New("this session is the deputy-owner's look at alerts: it can be read, and nothing can be written, renamed, stopped, ended or deleted in it")

// takesMessages is nil unless the session is a look at alerts (Fire, the app's own start of a turn, does not ask).
func (c *Chats) takesMessages(ctx context.Context, chatID int64) error {
	var look bool
	err := c.R.DB.QueryRow(ctx, `SELECT looks_at_alerts FROM ao.chats WHERE id=$1`, chatID).Scan(&look)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotYours
	}
	if err == nil && look {
		return ErrLook
	}
	return err
}

// titleMax is how long a session's name may be.
const titleMax = 80

// Session is one session of a user with an agent, as listed.
type Session struct {
	ID       int64
	Title    string // the name its user gave it; "" none
	Label    string // the title, else the start of the first thing the user wrote, else "New session"
	At       time.Time
	Schedule bool       // made by a schedule, which owns it
	Look     bool       // the deputy-owner's look at alerts: read only
	EndedAt  *time.Time // nil: not ended
	EndedWhy string     // button, idle or project
	EndedBy  string     // who pressed End session; "" for the idle timer
	DeleteAt *time.Time // when an ended session is deleted; nil: never, or not ended
	Ending   []string   // the end functions that have not succeeded yet
	Project  string     // the slug of the project the session is about; "": none
	Archived bool       // that project is archived: the session is read only
}

// labelLen is how much of the first message names a session.
const labelLen = 40

// Sessions are the user's sessions with the agent, newest first; those of the schedules and of the looks at alerts too, for the owner role only.
func (c *Chats) Sessions(ctx context.Context, agent string, by int64, role string) ([]Session, error) {
	rows, err := c.R.DB.Query(ctx, `SELECT ch.id, ch.title, ch.created_at, ch.schedule_id IS NOT NULL, ch.looks_at_alerts, ch.ended_at, coalesce(ch.ended_why,''), coalesce(who.name,''), ch.ending,
		coalesce((SELECT m.body FROM ao.messages m WHERE m.chat_id=ch.id AND m.role='user' ORDER BY m.id LIMIT 1),''),
		coalesce(p.slug,''), coalesce(p.archived_at IS NOT NULL, false)
		FROM ao.chats ch JOIN ao.agents a ON a.id=ch.agent_id LEFT JOIN ao.actors who ON who.id=ch.ended_by LEFT JOIN ao.projects p ON p.id=ch.project_id
		WHERE a.name=$1 AND (ch.created_by=$2 OR ((ch.schedule_id IS NOT NULL OR ch.looks_at_alerts) AND $3)) ORDER BY ch.id DESC`, agent, by, role == OwnerRole)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	days := c.days(ctx)
	var out []Session
	for rows.Next() {
		var s Session
		var first string
		if err := rows.Scan(&s.ID, &s.Title, &s.At, &s.Schedule, &s.Look, &s.EndedAt, &s.EndedWhy, &s.EndedBy, &s.Ending, &first, &s.Project, &s.Archived); err != nil {
			return nil, err
		}
		if s.Label = s.Title; s.Label == "" {
			s.Label = label(first)
		}
		if s.EndedAt != nil && days > 0 {
			t := s.EndedAt.AddDate(0, 0, int(days))
			s.DeleteAt = &t
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// label is the start of a first message on one line, cut when it is long.
func label(first string) string {
	first = richtext.Line(first)
	if first == "" {
		return "New session"
	}
	if r := []rune(first); len(r) > labelLen {
		return strings.TrimSpace(string(r[:labelLen])) + "…"
	}
	return first
}

// Newest is the user's newest session with the agent that has not ended and no schedule made; 0: there is none, and opening the page makes none.
func (c *Chats) Newest(ctx context.Context, agent string, by int64) (int64, error) {
	var id int64
	err := c.R.DB.QueryRow(ctx, `SELECT ch.id FROM ao.chats ch JOIN ao.agents a ON a.id=ch.agent_id WHERE a.name=$1 AND ch.created_by=$2 AND ch.schedule_id IS NULL AND ch.runs_project_id IS NULL AND ch.ended_at IS NULL
		ORDER BY ch.id DESC LIMIT 1`, agent, by).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// Start is the first message of a session: the session and the message are made together, so a refused message leaves no session and the same form sent twice makes one (dup true).
func (c *Chats) Start(ctx context.Context, agent string, by int64, key, text string, ups ...Upload) (chatID int64, dup bool, err error) {
	return c.StartFrom(ctx, agent, by, key, text, nil, ups...)
}

// StartFrom is Start for a message written beside a page of the app (nil: no page).
func (c *Chats) StartFrom(ctx context.Context, agent string, by int64, key, text string, page *PageRef, ups ...Upload) (chatID int64, dup bool, err error) {
	return c.StartAbout(ctx, agent, by, key, text, 0, page, ups...)
}

// ProjectChoice is a project a new session can be about.
type ProjectChoice struct {
	ID   int64
	Slug string
}

// Projects are the projects a new session can be about, by name.
func (c *Chats) Projects(ctx context.Context) ([]ProjectChoice, error) {
	rows, err := c.R.DB.Query(ctx, `SELECT p.id, p.slug FROM ao.projects p WHERE `+store.ListedProjectSQL+` ORDER BY p.slug`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ProjectChoice])
}

// ProjectOf is the project the session is about ("" for none) and whether it is archived.
func (c *Chats) ProjectOf(ctx context.Context, chatID int64) (slug string, archived bool, err error) {
	err = c.R.DB.QueryRow(ctx, `SELECT coalesce(p.slug,''), coalesce(p.archived_at IS NOT NULL, false) FROM ao.chats ch LEFT JOIN ao.projects p ON p.id=ch.project_id WHERE ch.id=$1`, chatID).Scan(&slug, &archived)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, ErrNotYours
	}
	return slug, archived, err
}

// StartAbout is StartFrom for a session about a project (0: none), chosen now and never changed.
func (c *Chats) StartAbout(ctx context.Context, agent string, by int64, key, text string, project int64, page *PageRef, ups ...Upload) (chatID int64, dup bool, err error) {
	text, pics, err := c.prepare(ctx, key, text, ups)
	if err != nil {
		return 0, false, err
	}
	tx, err := c.R.DB.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	if project != 0 {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.projects p WHERE p.id=$1 AND `+store.ListedProjectSQL+`)`, project).Scan(&ok); err != nil {
			return 0, false, err
		} else if !ok {
			return 0, false, errors.New("there is no such project to talk about; pick one from the list")
		}
	}
	err = tx.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by, first_key, project_id) SELECT a.id, $2, $3, nullif($4::bigint,0) FROM ao.agents a WHERE a.name=$1 AND `+live+`
		ON CONFLICT (agent_id, created_by, first_key) WHERE first_key IS NOT NULL DO NOTHING RETURNING id`, agent, by, key, project).Scan(&chatID)
	if errors.Is(err, pgx.ErrNoRows) { // the key made a session already, or there is no such agent
		err = c.R.DB.QueryRow(ctx, `SELECT ch.id FROM ao.chats ch JOIN ao.agents a ON a.id=ch.agent_id WHERE a.name=$1 AND ch.created_by=$2 AND ch.first_key=$3`, agent, by, key).Scan(&chatID)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, fmt.Errorf("there is no agent %s to chat with", agent)
		} else if err != nil {
			return 0, false, err
		}
		if _, err := stored(ctx, tx, chatID, key, text, pics); err != nil && !errors.Is(err, pgx.ErrNoRows) { // no such message: the key only made the session
			return chatID, true, err
		}
		return chatID, true, nil
	} else if err != nil {
		return 0, false, err
	}
	msg, _, err := addMessage(ctx, tx, chatID, by, key, text, page, pics)
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	if c.Research != nil { // a new session starts the owner's work over: the older sessions' research workspaces go with it
		if rerr := c.Research.EndOthers(ctx, agent, by, chatID); rerr != nil {
			log.Printf("chat: the research of the older sessions was not ended: %v", rerr)
		}
	}
	c.wg.Add(1)
	var told string
	if page != nil {
		told = page.Told
	}
	go func() { defer c.wg.Done(); c.turn(context.WithoutCancel(ctx), chatID, msg, told, text) }()
	return chatID, false, nil
}

// inChat runs f in a transaction that holds the session's lock.
func (c *Chats) inChat(ctx context.Context, chatID int64, f func(pgx.Tx) error) error {
	tx, err := c.R.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := lockChat(ctx, tx, chatID); err != nil {
		return err
	}
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// lockChat holds the session's row until the transaction ends: a message, a reply, a run, a stop, an end and a delete of one session go one after another. NO KEY, so that rows
// pointing at the session can still be written meanwhile; Delete takes the full lock.
func lockChat(ctx context.Context, tx pgx.Tx, chatID int64) error {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM ao.chats WHERE id=$1 FOR NO KEY UPDATE`, chatID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotYours
	}
	return err
}

// mine is nil for a session a person may change: their own, made by no schedule and no look at alerts.
func (c *Chats) mine(ctx context.Context, chatID, by int64) error {
	var scheduled, look bool
	var owner int64
	err := c.R.DB.QueryRow(ctx, `SELECT schedule_id IS NOT NULL, looks_at_alerts, created_by FROM ao.chats WHERE id=$1`, chatID).Scan(&scheduled, &look, &owner)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotYours
	case err != nil:
		return err
	case scheduled:
		return ErrSchedule
	case look:
		return ErrLook
	case owner != by:
		return ErrNotYours
	}
	return nil
}

// Rename names the user's session; an empty name shows the first words again.
func (c *Chats) Rename(ctx context.Context, chatID, by int64, title string) error {
	if err := c.mine(ctx, chatID, by); err != nil {
		return err
	}
	title = strings.Join(strings.Fields(Text(title)), " ")
	if utf8.RuneCountInString(title) > titleMax {
		return fmt.Errorf("a session's name is at most %d characters", titleMax)
	}
	_, err := c.R.DB.Exec(ctx, `UPDATE ao.chats SET title=$2 WHERE id=$1`, chatID, title)
	return err
}

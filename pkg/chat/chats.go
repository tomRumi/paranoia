package chat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/store"
)

// Chats are the threads of direct chat. A user message is stored once per client key (a double send is one message), and each new message starts one turn; the turns of one chat run one
// after another, because they share the agent's session (/state of the workspace chat-<id>).
type Chats struct {
	R *Runner
	// Research keeps the researcher's workspace of a deputy-owner chat; a New session ends the user's older chats' (slice 10). nil: none.
	Research *Research
	Files    *store.Cards // the artifact store of the card attachments, which holds the pictures of a message; nil: a message carries none
	locks    sync.Map     // chat id -> *sync.Mutex
	wg       sync.WaitGroup
}

// Message is one line of a thread.
type Message struct {
	ID          int64
	Role        string // user, agent, system
	Body        string
	RunID       int64
	At          time.Time
	Attachments []Attachment // the pictures sent with a user message, in order
	Pending     bool         // a user message that no answer or system line ends yet (reply_to): queued behind another turn, or running
	Research    string       // question or answer: a research line, linked to its research run (RunID); "" any other line
	// What the screen said of a research answer (migration 0747): scored, flagged or unscreened, "" for none (another line, or the screen switched off); the score when it was scored;
	// why it was not scored.
	ScreenOutcome string
	ScreenScore   *float64
	ScreenReason  string
}

// ErrNotYours is a chat that does not exist, or is another user's or another agent's: the page answers it as not found.
var ErrNotYours = errors.New("no such chat")

// live is an agent one can chat with: not archived, with a current version (a run needs one).
const live = `a.archived_at IS NULL AND a.current_version_id IS NOT NULL`

// Agents are the names of the agents one can chat with, read from the database, by name.
func (c *Chats) Agents(ctx context.Context) ([]string, error) {
	rows, err := c.R.DB.Query(ctx, `SELECT a.name FROM ao.agents a WHERE `+live+` ORDER BY a.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// OwnerRole is the role that reads and writes the chats of the schedules (the value of web/core User.MoveRole for the owner).
const OwnerRole = "owner"

// Open returns the newest chat of the user with the agent, made when there is none. A chat of a schedule (schedule_id) is not one the user opened: it is listed and readable (Sessions,
// Owns), never the one Open returns.
func (c *Chats) Open(ctx context.Context, agent string, by int64) (int64, error) {
	var id int64
	err := c.R.DB.QueryRow(ctx, `SELECT ch.id FROM ao.chats ch JOIN ao.agents a ON a.id=ch.agent_id WHERE a.name=$1 AND ch.created_by=$2 AND ch.schedule_id IS NULL ORDER BY ch.id DESC LIMIT 1`, agent, by).Scan(&id)
	if err == nil {
		return id, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	return c.New(ctx, agent, by)
}

// New starts another session of the user with the agent: a chat of its own, so the agent's CLI session is its own too (the workspace is chat-<id>).
func (c *Chats) New(ctx context.Context, agent string, by int64) (int64, error) {
	var id int64
	err := c.R.DB.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, $2 FROM ao.agents a WHERE a.name=$1 AND `+live+` RETURNING id`, agent, by).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("there is no agent %s to chat with", agent)
	}
	if err == nil && c.Research != nil { // a new session starts the owner's work over: the old chats' research workspaces and sessions go with it
		if rerr := c.Research.EndOthers(ctx, agent, by, id); rerr != nil {
			log.Printf("chat: the research of the older sessions was not ended: %v", rerr)
		}
	}
	return id, err
}

// Owns is nil when the chat is the user's chat with this agent, ErrNotYours when it is not. role is the login's move role (web/core User.MoveRole): the chat of a schedule belongs to the
// owner role, whoever made it, and to no other.
func (c *Chats) Owns(ctx context.Context, chatID int64, agent string, by int64, role string) error {
	var ok bool
	err := c.R.DB.QueryRow(ctx, `SELECT true FROM ao.chats ch JOIN ao.agents a ON a.id=ch.agent_id WHERE ch.id=$1 AND a.name=$2 AND (ch.created_by=$3 OR (ch.schedule_id IS NOT NULL AND $4))`, chatID, agent, by, role == OwnerRole).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotYours
	}
	return err
}

// Session is one chat of a user with an agent, as listed.
type Session struct {
	ID    int64
	Label string // the title, else the start of the first thing the user wrote, else "New session"
	At    time.Time
}

// labelLen is how much of the first message names a session.
const labelLen = 40

// Sessions are the user's chats with the agent, newest first; the chats of the schedules too, for the owner role only.
func (c *Chats) Sessions(ctx context.Context, agent string, by int64, role string) ([]Session, error) {
	rows, err := c.R.DB.Query(ctx, `SELECT ch.id, ch.title, ch.created_at,
		coalesce((SELECT m.body FROM ao.messages m WHERE m.chat_id=ch.id AND m.role='user' ORDER BY m.id LIMIT 1),'')
		FROM ao.chats ch JOIN ao.agents a ON a.id=ch.agent_id WHERE a.name=$1 AND (ch.created_by=$2 OR (ch.schedule_id IS NOT NULL AND $3)) ORDER BY ch.id DESC`, agent, by, role == OwnerRole)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		var s Session
		var first string
		if err := rows.Scan(&s.ID, &s.Label, &s.At, &first); err != nil {
			return nil, err
		}
		if s.Label == "" {
			s.Label = label(first)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// label is the start of a first message on one line, cut when it is long.
func label(first string) string {
	first = strings.Join(strings.Fields(first), " ")
	if first == "" {
		return "New session"
	}
	if r := []rune(first); len(r) > labelLen {
		return strings.TrimSpace(string(r[:labelLen])) + "…"
	}
	return first
}

// Send stores the user's text, and the pictures sent with it, under its client key and starts its turn. A message may be pictures alone. A key already stored returns the same
// message and starts nothing (dup true). A message that breaks a bound (pictures only, at most MaxImages, within the file cap) is refused in words and stores nothing.
func (c *Chats) Send(ctx context.Context, chatID, by int64, key, text string, ups ...Upload) (id int64, dup bool, err error) {
	id, text, dup, err = c.store(ctx, chatID, by, key, text, ups)
	if err != nil || dup {
		return id, dup, err
	}
	c.wg.Add(1)
	go func() { defer c.wg.Done(); c.turn(context.WithoutCancel(ctx), chatID, id, text) }()
	return id, false, nil
}

// store checks and stores a user message once per client key, with its pictures: its id, the trimmed text, and dup true when the key was stored before.
func (c *Chats) store(ctx context.Context, chatID, by int64, key, text string, ups []Upload) (id int64, trimmed string, dup bool, err error) {
	text = strings.TrimSpace(text)
	if text == "" && len(ups) == 0 {
		return 0, "", false, fmt.Errorf("write a message first")
	}
	if key == "" {
		return 0, "", false, fmt.Errorf("the message has no send key; reload the page")
	}
	pics, err := c.take(ctx, ups)
	if err != nil {
		return 0, "", false, err
	}
	id, dup, err = c.insertMessage(ctx, chatID, by, key, text, pics)
	return id, text, dup, err
}

// Wait waits for the turns in flight (tests).
func (c *Chats) Wait() { c.wg.Wait() }

func (c *Chats) lock(chatID int64) *sync.Mutex {
	m, _ := c.locks.LoadOrStore(chatID, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// turn runs the agent on one user message and stores its answer (or, when the run failed, a system line in words) with a link to the run.
func (c *Chats) turn(ctx context.Context, chatID, msgID int64, text string) {
	mu := c.lock(chatID)
	mu.Lock()
	defer mu.Unlock()
	var agent string
	var by int64
	if err := c.R.DB.QueryRow(ctx, `SELECT a.name, ch.created_by FROM ao.chats ch JOIN ao.agents a ON a.id=ch.agent_id WHERE ch.id=$1`, chatID).Scan(&agent, &by); err != nil {
		c.say(ctx, chatID, msgID, "system", "The turn could not start: "+err.Error(), 0, 0)
		return
	}
	mode, why, err := c.R.ChatMode(ctx)
	if err != nil {
		c.say(ctx, chatID, msgID, "system", "The turn could not start: "+err.Error(), 0, by)
		return
	}
	if mode, why, err = c.R.readOnlyAgent(ctx, agent, mode, why); err != nil {
		c.say(ctx, chatID, msgID, "system", "The turn could not start: "+err.Error(), 0, by)
		return
	}
	pics, err := c.wakeAttachments(ctx, msgID)
	if err != nil {
		c.say(ctx, chatID, msgID, "system", "The turn could not start: "+err.Error(), 0, by)
		return
	}
	t := Turn{Kind: "chat", RunKey: fmt.Sprintf("chat:%d:m%d", chatID, msgID), Agent: agent, Mode: mode, Workspace: fmt.Sprintf("chat-%d", chatID), ChatID: chatID, Attachments: pics}
	told := c.decisions(ctx, chatID, msgID)
	t.Message = told + text
	runID, fresh, err := c.R.Insert(ctx, t)
	if err == nil {
		err = c.markSession(ctx, chatID, runID)
	}
	if err != nil {
		c.say(ctx, chatID, msgID, "system", "The turn could not start: "+err.Error(), 0, by)
		return
	}
	if fresh { // the run's mode and the reason for it, in words, where the history is read
		c.R.DB.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, run_id, summary) VALUES ($1,'run','chat.mode',$2,$3)`, by, runID, "Chat run "+mode+": "+why)
	}
	c.R.DB.Exec(ctx, `UPDATE ao.messages SET run_id=$2 WHERE id=$1`, msgID, runID)
	o := c.R.Run(ctx, runID, t)
	switch {
	case o.Status == "ok" && o.Reply != "":
		c.say(ctx, chatID, msgID, "agent", o.Reply, runID, by)
	case o.Status == "ok":
		c.say(ctx, chatID, msgID, "system", "The turn ended without an answer.", runID, by)
	case o.Status == "running": // the app is stopping: Recover ends the message at the next start
	default:
		msg := fmt.Sprintf("The turn ended %s: %s.", o.Status, o.Reason)
		if o.Reply != "" {
			msg += " Its last words: " + o.Reply
		}
		c.say(ctx, chatID, msgID, "system", msg, runID, by)
	}
}

// markSession is research marking per session (slice 10C), set before the turn's run starts, so its first call is held already. The rule: a turn is research-marked when its chat
// holds a research answer line, in time or late, or an earlier turn of it was marked (a research call that ended with no answer gave its turn the run's reason). A chat is one session,
// so New session (a new chat) starts unmarked. Research text reaches the deputy-owner only through research() and the late-answer note (query_db cannot read it:
// ops/config-export-query-role.sql); the run that a research call answered in time, or told why there is none, is marked by Research.Ask at once.
func (c *Chats) markSession(ctx context.Context, chatID, runID int64) error {
	_, err := c.R.DB.Exec(ctx, `UPDATE ao.runs SET research_marked=true WHERE id=$1 AND NOT research_marked AND (EXISTS (SELECT 1 FROM ao.messages WHERE chat_id=$2 AND research='answer')
		OR EXISTS (SELECT 1 FROM ao.runs WHERE chat_id=$2 AND id<>$1 AND research_marked))`, runID, chatID)
	return err
}

// decisions is what came since the agent last spoke, in front of the owner's next words, so the agent's next turn reads it: what the owner decided (the system lines with no user message to
// end and no run: a held write done or dropped, with its result), and a research answer that came after its call stopped waiting (research_answer, whole; markSession marks the turn). Only lines
// after the previous user message and before this one: each is told once.
func (c *Chats) decisions(ctx context.Context, chatID, msgID int64) string {
	rows, err := c.R.DB.Query(ctx, `SELECT body, research_answer FROM ao.messages WHERE chat_id=$1 AND role='system' AND reply_to IS NULL AND (run_id IS NULL OR research_answer IS NOT NULL)
		AND id<$2 AND id>coalesce((SELECT max(id) FROM ao.messages WHERE chat_id=$1 AND role='user' AND id<$2),0) ORDER BY id`, chatID, msgID)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var l string
		var answer *string
		if rows.Scan(&l, &answer) != nil {
			continue
		}
		if answer != nil {
			b.WriteString(*answer + "\n\n")
		} else {
			b.WriteString("[The owner decided a write you proposed] " + l + "\n\n")
		}
	}
	return b.String()
}

// say stores an answer or a system line that ends the user message replyTo.
func (c *Chats) say(ctx context.Context, chatID, replyTo int64, role, body string, runID, by int64) {
	var run any
	if runID != 0 {
		run = runID
	}
	actor := by
	if role != "user" {
		c.R.DB.QueryRow(ctx, `SELECT agent_id FROM ao.chats WHERE id=$1`, chatID).Scan(&actor)
	}
	c.R.DB.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, run_id, reply_to, created_by) VALUES ($1,$2,$3,$4,$5,$6)`, chatID, role, body, run, replyTo, actor)
}

// Recover is the chats' clean-up at start, after the runner's sweep: a user message nothing ended did not survive the restart (its turn was running or queued in this process), so it
// is ended with a system line in words instead of vanishing.
func (c *Chats) Recover(ctx context.Context) (int, error) {
	tag, err := c.R.DB.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, run_id, reply_to, created_by)
		SELECT m.chat_id, 'system', 'Not answered: the app restarted before this turn ended. Send it again.', m.run_id, m.id, ch.agent_id FROM ao.messages m JOIN ao.chats ch ON ch.id=m.chat_id
		WHERE m.role='user' AND NOT EXISTS (SELECT 1 FROM ao.messages n WHERE n.reply_to=m.id)`)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// Messages is the thread, oldest first. A user message is Pending until an answer or a system line ends it (reply_to).
func (c *Chats) Messages(ctx context.Context, chatID int64) ([]Message, error) {
	rows, err := c.R.DB.Query(ctx, `SELECT m.id, m.role, m.body, coalesce(m.run_id,0), m.created_at,
		m.role='user' AND NOT EXISTS (SELECT 1 FROM ao.messages n WHERE n.reply_to=m.id), coalesce(m.research,''), coalesce(m.screen_outcome,''), m.screen_score, coalesce(m.screen_reason,'')
		FROM ao.messages m WHERE m.chat_id=$1 ORDER BY m.id`, chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Role, &m.Body, &m.RunID, &m.At, &m.Pending, &m.Research, &m.ScreenOutcome, &m.ScreenScore, &m.ScreenReason); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, c.withAttachments(ctx, out)
}

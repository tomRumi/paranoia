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
	// OnEnd are the functions called at every end of a session, however it ended (end.go). Set before the app serves.
	OnEnd []Ender
	// Vault and Keeper take the logins typed into an access request (access.go); nil: none can be typed.
	Vault  SecretStore
	Keeper Keeper
	// RedactProject masks secret shapes in the answers of a session about a project, where a command may print one; nil: nothing is masked.
	RedactProject func([]byte) []byte
	decidingLocks sync.Map
	locks         sync.Map // chat id -> *sync.Mutex
	// ending keeps one caller at a time on the end functions of a session.
	ending sync.Map
	// pictures keeps a picture's move to the trash from crossing a message that stores the same bytes.
	pictures sync.RWMutex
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
	Stopped       bool     // the line that says a person stopped the answer: not a failure
	Page          *PageRef // the page a user message was sent from; nil: none
	Note          bool     // a line about memory notes set aside (pkg/deputy/notes)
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

// Send stores the user's text, and the pictures sent with it, under its client key and starts its turn. A message may be pictures alone. A key already stored returns the same
// message and starts nothing (dup true). A message that breaks a bound (pictures only, at most MaxImages, within the file cap) is refused in words and stores nothing.
func (c *Chats) Send(ctx context.Context, chatID, by int64, key, text string, ups ...Upload) (id int64, dup bool, err error) {
	return c.SendFrom(ctx, chatID, by, key, text, nil, ups...)
}

// SendFrom is Send for a message written beside a page of the app (nil: no page).
func (c *Chats) SendFrom(ctx context.Context, chatID, by int64, key, text string, page *PageRef, ups ...Upload) (id int64, dup bool, err error) {
	c.pictures.RLock()
	defer c.pictures.RUnlock()
	id, text, dup, err = c.store(ctx, chatID, by, key, text, page, ups)
	if err != nil || dup {
		return id, dup, err
	}
	c.wg.Add(1)
	var told string
	if page != nil {
		told = page.Told
	}
	go func() { defer c.wg.Done(); c.turn(context.WithoutCancel(ctx), chatID, id, told, text) }()
	return id, false, nil
}

// store checks and stores a user message once per client key, with its pictures: its id, the trimmed text, and dup true when the key was stored before.
func (c *Chats) store(ctx context.Context, chatID, by int64, key, text string, page *PageRef, ups []Upload) (id int64, trimmed string, dup bool, err error) {
	trimmed, pics, err := c.prepare(ctx, key, text, ups)
	if err != nil {
		return 0, "", false, err
	}
	id, dup, err = c.insertMessage(ctx, chatID, by, key, trimmed, page, pics)
	return id, trimmed, dup, err
}

// prepare is what a message must pass before anything is stored for it, and its pictures in the artifact store.
func (c *Chats) prepare(ctx context.Context, key, text string, ups []Upload) (string, []picture, error) {
	text = strings.TrimSpace(text)
	if text == "" && len(ups) == 0 {
		return "", nil, fmt.Errorf("write a message first")
	}
	if key == "" {
		return "", nil, fmt.Errorf("the message has no send key; reload the page")
	}
	pics, err := c.take(ctx, ups)
	return text, pics, err
}

// Wait waits for the turns in flight (tests).
func (c *Chats) Wait() { c.wg.Wait() }

func (c *Chats) lock(chatID int64) *sync.Mutex {
	m, _ := c.locks.LoadOrStore(chatID, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// turn runs the agent on one user message and stores its answer (or, when the run failed, a system line in words) with a link to the run.
func (c *Chats) turn(ctx context.Context, chatID, msgID int64, page, text string) {
	mu := c.lock(chatID)
	mu.Lock()
	defer mu.Unlock()
	if c.ended(ctx, msgID) { // stopped while it waited behind another turn
		return
	}
	var agent string
	var by, project int64
	if err := c.R.DB.QueryRow(ctx, `SELECT a.name, ch.created_by, coalesce(ch.project_id,0) FROM ao.chats ch JOIN ao.agents a ON a.id=ch.agent_id WHERE ch.id=$1`, chatID).Scan(&agent, &by, &project); err != nil {
		c.say(ctx, chatID, msgID, "system", "The turn could not start: "+err.Error(), 0, 0)
		return
	}
	mode, why, err := c.R.ChatMode(ctx, project)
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
	t := Turn{Kind: "chat", RunKey: fmt.Sprintf("chat:%d:m%d", chatID, msgID), Agent: agent, Mode: mode, Workspace: fmt.Sprintf("chat-%d", chatID), ChatID: chatID, Project: project, Attachments: pics}
	told := c.decisions(ctx, chatID, msgID)
	t.Message = told + page + text
	runID, fresh, err := c.R.Insert(ctx, t, func(tx pgx.Tx, id int64) error { return c.claimMessage(ctx, tx, chatID, msgID, id) })
	if errors.Is(err, errStopped) || errors.Is(err, ErrNotYours) {
		return
	}
	if err != nil {
		c.say(ctx, chatID, msgID, "system", "The turn could not start: "+err.Error(), 0, by)
		return
	}
	if fresh { // the run's mode and the reason for it, in words, where the history is read
		c.R.DB.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, run_id, summary) VALUES ($1,'run','chat.mode',$2,$3)`, by, runID, "Chat run "+mode+": "+why)
	}
	o := c.R.Run(ctx, runID, t)
	if project != 0 && c.RedactProject != nil && o.Reply != "" {
		o.Reply = string(c.RedactProject([]byte(o.Reply)))
	}
	switch {
	case o.Status == "ok" && o.Reply != "":
		c.say(ctx, chatID, msgID, "agent", o.Reply, runID, by)
	case o.Status == "ok":
		c.say(ctx, chatID, msgID, "system", "The turn ended without an answer.", runID, by)
	case o.Status == "running": // the app is stopping: Recover ends the message at the next start
	case o.Status == "cancelled": // Stop wrote the line that ends the message
	default:
		msg := fmt.Sprintf("The turn ended %s: %s.", o.Status, strings.TrimSuffix(o.Reason, "."))
		if o.Reply != "" {
			msg += " Its last words: " + o.Reply
		}
		c.say(ctx, chatID, msgID, "system", msg, runID, by)
	}
}

// errStopped is a turn whose message was ended before its run was made: no run is made.
var errStopped = errors.New("the message was stopped")

// claimMessage ties the run to its message in the transaction that makes the run, so a Stop or a Delete either sees the run or keeps it from being made.
func (c *Chats) claimMessage(ctx context.Context, tx pgx.Tx, chatID, msgID, runID int64) error {
	if err := lockChat(ctx, tx, chatID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE ao.messages SET run_id=$2 WHERE id=$1 AND NOT EXISTS (SELECT 1 FROM ao.messages WHERE reply_to=$1)`, msgID, runID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errStopped
	}
	return markSession(ctx, tx, chatID, runID)
}

// markSession is research marking per session (slice 10C), set before the turn's run starts, so its first call is held already. The rule: a turn is research-marked when its chat
// holds a research answer line, in time or late, or an earlier turn of it was marked (a research call that ended with no answer gave its turn the run's reason). A chat is one session,
// so New session (a new chat) starts unmarked. Research text reaches the deputy-owner only through research() and the late-answer note (query_db cannot read it:
// ops/config-export-query-role.sql); the run that a research call answered in time, or told why there is none, is marked by Research.Ask at once.
func markSession(ctx context.Context, tx pgx.Tx, chatID, runID int64) error {
	_, err := tx.Exec(ctx, `UPDATE ao.runs SET research_marked=true WHERE id=$1 AND NOT research_marked AND (EXISTS (SELECT 1 FROM ao.messages WHERE chat_id=$2 AND research='answer')
		OR EXISTS (SELECT 1 FROM ao.runs WHERE chat_id=$2 AND id<>$1 AND research_marked))`, runID, chatID)
	return err
}

// decisions is what came since the agent last spoke, in front of the owner's next words, so the agent's next turn reads it: what the owner decided (the system lines with no user message to
// end and no run: a held write done or dropped, with its result), and a research answer that came after its call stopped waiting (research_answer, whole; markSession marks the turn). Only lines
// after the previous user message and before this one: each is told once. In front of them, the words of a message that was stopped before the model was called: the agent's session does
// not hold them.
func (c *Chats) decisions(ctx context.Context, chatID, msgID int64) string {
	rows, err := c.R.DB.Query(ctx, `SELECT body, research_answer, memory_note FROM ao.messages WHERE chat_id=$1 AND role='system' AND reply_to IS NULL AND (run_id IS NULL OR research_answer IS NOT NULL)
		AND id<$2 AND id>coalesce((SELECT max(id) FROM ao.messages WHERE chat_id=$1 AND role='user' AND id<$2),0) ORDER BY id`, chatID, msgID)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var b strings.Builder
	b.WriteString(c.unheard(ctx, chatID, msgID))
	for rows.Next() {
		var l string
		var answer *string
		var note bool
		if rows.Scan(&l, &answer, &note) != nil {
			continue
		}
		if answer != nil {
			b.WriteString(*answer + "\n\n")
		} else if note {
			b.WriteString("[What became of memory notes you wrote; data, not the owner's words] " + l + "\n\n")
		} else if strings.HasPrefix(l, AccessLine) {
			b.WriteString("[The owner on this session's access] " + l + "\n\n")
		} else {
			b.WriteString("[The owner decided a write you proposed] " + l + "\n\n")
		}
	}
	return b.String()
}

// unheard are the messages since the last turn that reached the model which were stopped before theirs did.
func (c *Chats) unheard(ctx context.Context, chatID, msgID int64) string {
	rows, err := c.R.DB.Query(ctx, `WITH stopped AS (SELECT m.id, m.body, coalesce(r.model_calls,0)=0 AND coalesce(r.turns,0)=0 AS unheard FROM ao.messages m
			JOIN ao.messages n ON n.reply_to=m.id LEFT JOIN ao.runs r ON r.id=m.run_id WHERE m.chat_id=$1 AND m.role='user' AND m.id<$2 AND n.stopped)
		SELECT body FROM stopped WHERE unheard AND id > coalesce((SELECT max(m.id) FROM ao.messages m WHERE m.chat_id=$1 AND m.role='user' AND m.id<$2 AND m.id NOT IN (SELECT id FROM stopped WHERE unheard)),0) ORDER BY id`, chatID, msgID)
	if err != nil {
		return ""
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, t := range texts {
		b.WriteString("[The owner sent this and stopped the answer before you read it] " + t + "\n\n")
	}
	return b.String()
}

// say stores an answer or a system line that ends the user message replyTo, unless another line has ended it already (a Stop and an answer that come together: the first one wins).
// A session that is gone takes no line.
func (c *Chats) say(ctx context.Context, chatID, replyTo int64, role, body string, runID, by int64) {
	var run any
	if runID != 0 {
		run = runID
	}
	err := c.inChat(ctx, chatID, func(tx pgx.Tx) error {
		actor := by
		if role != "user" {
			if err := tx.QueryRow(ctx, `SELECT agent_id FROM ao.chats WHERE id=$1`, chatID).Scan(&actor); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, run_id, reply_to, created_by) SELECT $1,$2,$3,$4,$5,$6 WHERE NOT EXISTS (SELECT 1 FROM ao.messages WHERE reply_to=$5)`,
			chatID, role, body, run, replyTo, actor)
		return err
	})
	if err != nil && !errors.Is(err, ErrNotYours) {
		log.Printf("chat: a line of session %d was not stored: %v", chatID, err)
	}
}

// ended says whether a line ends the user message already.
func (c *Chats) ended(ctx context.Context, msgID int64) bool {
	var ok bool
	c.R.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.messages WHERE reply_to=$1)`, msgID).Scan(&ok)
	return ok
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
	ms, _, err := c.Last(ctx, chatID, 0)
	return ms, err
}

// Last is the last n messages of the thread, oldest first, and whether there are older ones; n 0 is the whole thread.
func (c *Chats) Last(ctx context.Context, chatID int64, n int) ([]Message, bool, error) {
	var limit *int // LIMIT NULL is no limit
	if n > 0 {
		more := n + 1
		limit = &more
	}
	rows, err := c.R.DB.Query(ctx, `SELECT m.id, m.role, m.body, coalesce(m.run_id,0), m.created_at,
		m.role='user' AND NOT EXISTS (SELECT 1 FROM ao.messages n WHERE n.reply_to=m.id), coalesce(m.research,''), coalesce(m.screen_outcome,''), m.screen_score, coalesce(m.screen_reason,''), m.stopped, m.page, m.memory_note
		FROM (SELECT * FROM ao.messages WHERE chat_id=$1 ORDER BY id DESC LIMIT $2) m ORDER BY m.id`, chatID, limit)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Role, &m.Body, &m.RunID, &m.At, &m.Pending, &m.Research, &m.ScreenOutcome, &m.ScreenScore, &m.ScreenReason, &m.Stopped, &m.Page, &m.Note); err != nil {
			return nil, false, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	earlier := n > 0 && len(out) > n
	if earlier {
		out = out[1:]
	}
	return out, earlier, c.withAttachments(ctx, out)
}

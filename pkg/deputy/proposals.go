package deputy

import (
	"agent_orchestrator/pkg/cut"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Proposal sources: a write tool of the deputy-owner's own server, or a call to a tool server that carries a credential (held by the broker).
const (
	SourceDeputy     = "deputy"
	SourceToolServer = "toolserver"
)

// HeldWords is what the agent is told when its write is held (an attended run proposes; the owner's click does).
const HeldWords = "proposed; waiting for the owner. Nothing was done. The owner sees it in the thread with Do it and Drop; the result will be in the thread when they decide."

// Proposal is one held write of a chat run: an attended one (open egress) or a research-marked one.
type Proposal struct {
	ID, ChatID, RunID int64
	Source            string
	Name, Tool        string // deputy: the tool in Name, and in Tool the words of what a widening change would allow; toolserver: the server in Name and its tool in Tool
	Args              json.RawMessage
	Status, Result    string
	At                time.Time
}

// Full is the whole of what Do it would do, never cut: the tool (or server and tool) and every argument, indented. The thread shows this; the owner confirms what they can read.
func (p Proposal) Full() string {
	what := p.Name
	if p.Source == SourceToolServer {
		what = p.Name + " / " + p.Tool
	} else if p.Tool != "" {
		what = p.Tool + "\n\n" + p.Name
	}
	var buf bytes.Buffer
	if json.Indent(&buf, p.Args, "", "  ") != nil {
		buf.Reset()
		buf.Write(p.Args)
	}
	return what + "\n" + buf.String()
}

// Line is the proposal in short words, for the history row and the system line; it is cut, so what the owner confirms is read from Full.
func (p Proposal) Line() string {
	what := p.Name
	if p.Source == SourceToolServer {
		what = p.Name + " / " + p.Tool
	}
	a := strings.TrimSpace(string(p.Args))
	if len(a) > 600 {
		a = cut.At(a, 600) + "..."
	}
	if p.Source == SourceDeputy && p.Tool != "" {
		what = p.Tool + " " + what
	}
	return what + " " + a
}

// Proposals stores the held writes (ao.proposals, migration 0744) and decides them.
type Proposals struct {
	DB *pgxpool.Pool
	// Exec does a confirmed proposal outside any run: the deputy-owner's tools server for SourceDeputy, the broker for SourceToolServer (cmd/ao wires both). Its error is the failure in words.
	Exec func(ctx context.Context, p Proposal) (string, error)
}

// Propose stores one held write of the run's chat and returns its id. Only a run whose writes are held proposes: open egress (an attended turn), or research-marked (slice 10C); a
// change that widens the deputy-owner's rights (its words in tool) is held in any chat run.
func (s *Proposals) Propose(ctx context.Context, runID int64, source, name, tool string, args json.RawMessage) (int64, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	var id int64
	err := s.DB.QueryRow(ctx, `INSERT INTO ao.proposals(chat_id, run_id, source, name, tool, args) SELECT r.chat_id, r.id, $2, $3, $4, $5::jsonb FROM ao.runs r WHERE r.id=$1 AND (r.open_egress OR r.writes_held OR r.research_marked OR ($2='deputy' AND $4<>'')) AND r.chat_id IS NOT NULL RETURNING id`,
		runID, source, name, tool, string(args)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("run R-%d has no open egress, no research mark or no chat: nothing to propose", runID)
	}
	return id, err
}

// Pending lists the chat's proposals nobody decided yet, oldest first.
func (s *Proposals) Pending(ctx context.Context, chatID int64) ([]Proposal, error) {
	rows, err := s.DB.Query(ctx, `SELECT id, chat_id, run_id, source, name, tool, args, status, result, created_at FROM ao.proposals WHERE chat_id=$1 AND status='pending' ORDER BY id`, chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Proposal
	for rows.Next() {
		var p Proposal
		var a []byte
		if err := rows.Scan(&p.ID, &p.ChatID, &p.RunID, &p.Source, &p.Name, &p.Tool, &a, &p.Status, &p.Result, &p.At); err != nil {
			return nil, err
		}
		p.Args = a
		out = append(out, p)
	}
	return out, rows.Err()
}

// claim moves a pending proposal of the chat to `to` for the deciding user, once: a second click finds it decided and gets words, not a second execution.
func (s *Proposals) claim(ctx context.Context, id, chatID, by int64, to string) (Proposal, error) {
	var p Proposal
	var a []byte
	gone := fmt.Errorf("this proposal is already decided, or is not in this session")
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return p, err
	}
	defer tx.Rollback(ctx)
	// the session's row is locked as pkg/chat locks it, so a session is never deleted under a write being carried out
	var chat int64
	if err := tx.QueryRow(ctx, `SELECT id FROM ao.chats WHERE id=$1 FOR NO KEY UPDATE`, chatID).Scan(&chat); errors.Is(err, pgx.ErrNoRows) {
		return p, gone
	} else if err != nil {
		return p, err
	}
	err = tx.QueryRow(ctx, `UPDATE ao.proposals SET status=$4, decided_by=$3, decided_at=now() WHERE id=$1 AND chat_id=$2 AND status='pending'
		RETURNING id, chat_id, run_id, source, name, tool, args, status, result, created_at`, id, chatID, by, to).Scan(&p.ID, &p.ChatID, &p.RunID, &p.Source, &p.Name, &p.Tool, &a, &p.Status, &p.Result, &p.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, gone
	} else if err != nil {
		return p, err
	}
	p.Args = a
	return p, tx.Commit(ctx)
}

// DoIt runs a pending proposal as the deputy-owner, confirmed by the owner `by`: the history says so under the owner's name, the action itself is recorded by its own service under the
// deputy-owner's (the class switches still apply: a refusal is the result), and the outcome goes into the thread as a system line the next turn is told.
func (s *Proposals) DoIt(ctx context.Context, id, chatID, by int64) (string, error) {
	p, err := s.claim(ctx, id, chatID, by, "running")
	if err != nil {
		return "", err
	}
	// from here the owner has decided: the doing and its record must not depend on the request that carried the click (a closed tab cancels it), so they run on a context of their own
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	s.DB.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, run_id, summary) VALUES ($1,'run','proposal.confirmed',$2,$3)`, by, p.RunID,
		"The owner confirmed a proposal of the deputy-owner's chat run, done as the deputy-owner: "+p.Line())
	if s.Exec == nil {
		return s.finish(ctx, p, "", fmt.Errorf("this app has no way to run a confirmed proposal"))
	}
	out, err := s.Exec(ctx, p)
	return s.finish(ctx, p, out, err)
}

func (s *Proposals) finish(ctx context.Context, p Proposal, out string, err error) (string, error) {
	status, line := "done", "The owner confirmed: "+p.Line()+"\nDone. Result: "+out
	if err != nil {
		status, line = "failed", "The owner confirmed: "+p.Line()+"\nIt did not happen: "+err.Error()
	}
	s.DB.Exec(ctx, `UPDATE ao.proposals SET status=$2, result=$3 WHERE id=$1`, p.ID, status, strings.TrimSpace(out+" "+errText(err)))
	s.say(ctx, p.ChatID, line)
	return out, err
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Drop records that the owner dropped a pending proposal: nothing is done, the thread says so.
func (s *Proposals) Drop(ctx context.Context, id, chatID, by int64) error {
	p, err := s.claim(ctx, id, chatID, by, "dropped")
	if err != nil {
		return err
	}
	s.DB.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, run_id, summary) VALUES ($1,'run','proposal.dropped',$2,$3)`, by, p.RunID, "The owner dropped a proposal of the deputy-owner's chat run: "+p.Line())
	s.say(ctx, p.ChatID, "The owner dropped: "+p.Line()+"\nNothing was done.")
	return nil
}

// say appends a system line with no user message to end (reply_to NULL): the next turn of the chat is told it (pkg/chat turn).
func (s *Proposals) say(ctx context.Context, chatID int64, body string) {
	s.DB.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, created_by) SELECT id, 'system', $2, agent_id FROM ao.chats WHERE id=$1`, chatID, body)
}

// Recover is the clean-up at start: a proposal a crash left `running` (claimed by Do it, never finished) is marked failed, and the thread says it may or may not have happened. It returns how many.
func (s *Proposals) Recover(ctx context.Context) (int, error) {
	rows, err := s.DB.Query(ctx, `UPDATE ao.proposals SET status='failed', result='the app stopped while this was being done' WHERE status='running' RETURNING chat_id, source, name, tool, args`)
	if err != nil {
		return 0, err
	}
	type lost struct {
		chat int64
		p    Proposal
	}
	var ls []lost
	for rows.Next() {
		var l lost
		var a []byte
		if err := rows.Scan(&l.chat, &l.p.Source, &l.p.Name, &l.p.Tool, &a); err != nil {
			rows.Close()
			return 0, err
		}
		l.p.Args = a
		ls = append(ls, l)
	}
	rows.Close()
	for _, l := range ls {
		s.say(ctx, l.chat, "The owner confirmed: "+l.p.Line()+"\nThe app stopped while this was being done: it may or may not have happened. Check before asking again.")
	}
	return len(ls), rows.Err()
}

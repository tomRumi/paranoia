// Package review is the weekly review of the runs: what recurs in the send-backs, the figures a proposal can name, the proposals with what they should move, and the text put under the
// review's prompt. The counting is pkg/report's; nothing here reads a transcript and nothing changes an agent, a skill, a workflow or a rule.
package review

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/report"
)

// DB is the database, or a transaction on it.
type DB interface {
	report.Querier
	QueryRow(context.Context, string, ...any) pgx.Row
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// Window is how far back findings and a proposal's "before" reach, and how long after Done its "after" is counted.
const Window = 28 * 24 * hour

// The weekly review as the product ships it: an ordinary scheduled task the owner edits, turns off or removes under Settings, Deputy-owner.
const (
	Name   = "Weekly review"
	Spec   = "weekly on monday at 05:00"
	Prompt = `Review the last week's work from the figures below. Paranoia counted them from the runs; do not count again from transcripts.

1. Say for each earlier proposal that is finished whether it helped, quoting its before and after figures and how many days have passed.
2. Look at the findings. For each one without an open proposal, find the cause (read the cards and runs it names) and file at most one proposal with file_proposal, giving the evidence cards and the figure of the report that should move. File nothing you cannot tie to a finding or to a figure below. Do not file again what is open, or what was closed, unless the closed reason no longer holds, and then say so in your answer.
3. When the cause is in Paranoia itself, file it in the project paranoia. When the message below says this server has no such project, write the complete card (title, evidence, the exact change, criteria) in your answer under the heading "For the Paranoia project" and file nothing for it.
4. A lesson is only proposed: never change instructions, skills, workflows or memory rules yourself.

Answer briefly and put what matters first: what helped, what did not, what you filed, and "nothing to report" when there is nothing.`
)

// IsReviewRun: the run answers the message the weekly review fired, not one a person typed into its chat later.
func IsReviewRun(ctx context.Context, db DB, run int64) (is bool, err error) {
	err = db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.runs r JOIN ao.chats c ON c.id=r.chat_id JOIN ao.schedules s ON s.id=c.schedule_id
		WHERE r.id=$1 AND s.duty='review' AND NOT r.attended
			AND r.run_key = 'chat:'||c.id||':m'||(SELECT min(m.id) FROM ao.messages m WHERE m.chat_id=c.id AND m.role='user'))`, run).Scan(&is)
	return is, err
}

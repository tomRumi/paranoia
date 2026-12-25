package render

import (
	"context"
	"fmt"
	"strings"
	"time"

	"agent_orchestrator/pkg/store"
)

// How many history rows and earlier runs history.md itself shows.
const (
	historyMax = 60
	runsMax    = 10
)

// historyText is /inbox/history.md: the card, its scope, what happened to it, and the earlier runs. A long list is shortened with a statement that names the file with all of it (design 9.1).
func (r *Renderer) historyText(ctx context.Context, x *run, w wholes) (string, error) {
	var b strings.Builder
	if x.CardID == 0 {
		return "# No card\n\nThis run is not on a card: it is a direct turn (a chat, or a check you were asked for). The message says what it is about.\n", nil
	}
	fmt.Fprintf(&b, "# Card %s: %s\n\n%s\n\n", x.Key, x.Title, strings.TrimSpace(x.Body))
	if strings.TrimSpace(x.Scope) != "" {
		fmt.Fprintf(&b, "## Scope\n\n%s\n\n", strings.TrimSpace(x.Scope))
	}
	if err := r.tagLines(ctx, &b, x.CardID, w); err != nil {
		return "", err
	}
	crit, err := store.Criteria(ctx, r.Pool, x.CardID)
	if err != nil {
		return "", err
	}
	if len(crit) > 0 { // the rows a checker grades, by id; the grade and who set it are what the card shows too
		b.WriteString("## Acceptance criteria\n\n")
		for _, c := range crit {
			state := "not tested"
			if c.Passed != nil && *c.Passed {
				state = "passed, set by " + c.SetBy
			} else if c.Passed != nil {
				state = "failed, set by " + c.SetBy
			}
			fmt.Fprintf(&b, "- %s (%s): %s\n", c.ID, state, w.line("criterion-"+c.ID+".md", c.Text, 2000))
		}
		b.WriteString("\n")
	}
	happened, err := r.historyRows(ctx, x, w)
	if err != nil {
		return "", err
	}
	found, err := r.saidSections(ctx, x, w)
	if err != nil {
		return "", err
	}
	runs, err := r.earlierRuns(ctx, x, w)
	if err != nil {
		return "", err
	}
	b.WriteString(found + happened + runs)
	return b.String(), nil
}

// historyRows is what has happened to the card, oldest first.
func (r *Renderer) historyRows(ctx context.Context, x *run, w wholes) (string, error) {
	rows, err := r.Pool.Query(ctx, `SELECT h.id, h.at, a.name, h.kind, h.summary FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.card_id=$1 AND h.kind IN ('comment','gate','card','run') ORDER BY h.id`, x.CardID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id int64
		var at time.Time
		var who, kind, sum string
		if err := rows.Scan(&id, &at, &who, &kind, &sum); err != nil {
			return "", err
		}
		lines = append(lines, fmt.Sprintf("- %s %s (%s): %s", at.UTC().Format("2006-01-02 15:04"), who, kind, w.line(fmt.Sprintf("history-%d.md", id), sum, 600)))
	}
	out := "## What has happened to the card\n\n"
	if len(lines) > historyMax {
		out += fmt.Sprintf("(Cut: only the last %d entries are shown; all %d are in %s.)\n", historyMax, len(lines), w.all("history-all.md", lines))
		lines = lines[len(lines)-historyMax:]
	}
	return out + strings.Join(lines, "\n") + "\n\n", rows.Err()
}

// earlierRuns lists the card's other runs, newest first.
func (r *Renderer) earlierRuns(ctx context.Context, x *run, w wholes) (string, error) {
	rows, err := r.Pool.Query(ctx, `SELECT r.id, a.name, coalesce(r.node_id,''), r.status, coalesce(r.reason,''), coalesce(r.result->>'verdict',''), coalesce(r.result->>'summary','') FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id
		WHERE r.card_id=$1 AND r.id<>$2 ORDER BY r.id DESC`, x.CardID, x.ID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id int64
		var who, node, st, reason, verdict, sum string
		if err := rows.Scan(&id, &who, &node, &st, &reason, &verdict, &sum); err != nil {
			return "", err
		}
		lines = append(lines, "- "+w.runLine(id, who, node, st, verdict, sum, reason))
	}
	out := "## Earlier runs on this card (newest first)\n\n"
	switch {
	case len(lines) == 0:
		out += "None.\n"
	case len(lines) > runsMax:
		every := w.all("runs-all.md", lines)
		out += strings.Join(lines[:runsMax], "\n") + fmt.Sprintf("\n(Cut: only the newest %d runs are shown; all %d are in %s.)\n", runsMax, len(lines), every)
	default:
		out += strings.Join(lines, "\n") + "\n"
	}
	return out, rows.Err()
}

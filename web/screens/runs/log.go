package runs

import (
	"context"
	_ "embed"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// LineTpl defines the template "log_line": one line of a run's log as the run page draws it, live and loaded. Other screens that show a run's log (the chat thread) parse the same text.
//
//go:embed templates/log_line.html
var LineTpl string

// Line is one line of a run's log (ao.log_lines), with its time as drawn.
type Line struct {
	Seq        int64
	Kind, Text string
	At         string
}

// Log reads a run's log lines and takes the run's own secrets out of them: the one way any screen shows them.
type Log struct {
	DB     *pgxpool.Pool
	Redact Redactor
}

func (r *R) logs() Log { return Log{DB: r.DB, Redact: r.Redact} }

// Tail is the last n lines after seq `since`, oldest first, cleaned. With kinds, only lines of those kinds (log_lines.kind).
func (l Log) Tail(ctx context.Context, run, since int64, n int, kinds ...string) ([]Line, error) {
	if kinds == nil {
		kinds = []string{} // an empty array, not NULL: every kind
	}
	rows, err := l.DB.Query(ctx, `SELECT * FROM (SELECT seq, kind, text, at FROM ao.log_lines WHERE run_id=$1 AND seq>$2 AND (cardinality($4::text[])=0 OR kind=ANY($4)) ORDER BY seq DESC LIMIT $3) t ORDER BY seq`, run, since, n, kinds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Line
	for rows.Next() {
		var x Line
		var at time.Time
		if rows.Scan(&x.Seq, &x.Kind, &x.Text, &at) == nil {
			x.At = at.UTC().Format("15:04:05 UTC")
			out = append(out, x)
		}
	}
	l.CleanLines(ctx, run, out)
	return out, rows.Err()
}

// withheld is what a line or a transcript shows when the broker could not say which secrets to take out: nothing of the text is shown.
const withheld = "[withheld: the secrets of this run cannot be checked right now (the broker does not answer); reload in a moment]"

// runKey of a run: the broker knows a run by it.
func (l Log) runKey(ctx context.Context, id int64) (string, error) {
	var key string
	err := l.DB.QueryRow(ctx, `SELECT run_key FROM ao.runs WHERE id=$1`, id).Scan(&key)
	return key, err
}

// Clean takes the run's own secret values out of text (finding 2 of the slice-3 review: an agent that prints its environment put its key in the log and the transcript). It fails closed: an
// error means the text must not be shown.
func (l Log) Clean(ctx context.Context, id int64, text []byte) ([]byte, error) {
	if l.Redact == nil || len(text) == 0 {
		return text, nil
	}
	key, err := l.runKey(ctx, id)
	if err != nil {
		return nil, err
	}
	return l.Redact.Redact(ctx, key, text)
}

// CleanLines cleans the texts of log lines in one call (a NUL joins them: parse in pkg/runlog removes NULs from every line, so none can come from a line).
func (l Log) CleanLines(ctx context.Context, id int64, lines []Line) {
	if l.Redact == nil || len(lines) == 0 {
		return
	}
	parts := make([]string, len(lines))
	for i := range lines {
		parts[i] = lines[i].Text
	}
	out, err := l.Clean(ctx, id, []byte(strings.Join(parts, "\x00")))
	back := strings.Split(string(out), "\x00")
	for i := range lines {
		if err != nil || len(back) != len(lines) {
			lines[i].Text = withheld
		} else {
			lines[i].Text = back[i]
		}
	}
}

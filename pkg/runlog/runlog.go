// Package runlog copies what a live run writes to /outbox/events.jsonl into log_lines (design 8.1, 14: "log live by SSE" on the run page). The harness translates its own event stream into
// that file while it runs (harness/lib/common.sh); this reads it through agentfs, because the outbox is the agent's, and writes one row per line. The position in the file is
// runs.log_offset, moved in the same transaction as the rows, so a restart or a second collector cannot repeat or lose a line.
package runlog

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/agentfs"
)

// Collector reads the outbox of every live run, and of runs that ended a moment ago (the last lines are written as the container exits).
type Collector struct {
	DB     *pgxpool.Pool
	RunDir string // <RunDir>/<container name>/outbox
	Every  time.Duration
	// Mask takes secret shapes out of the lines of a session about a project; nil: none.
	Mask func([]byte) []byte
}

const (
	chunk     = 256 << 10 // bytes read per run per pass
	lineMax   = 2000      // characters of one line kept
	grace     = 3 * time.Minute
	perPass   = 500
	tickEvery = time.Second
)

// kinds maps the harness's event kinds to log_lines.kind (the table's CHECK): llm = the agent's own words.
var kinds = map[string]string{"llm": "a", "log": "t", "consult": "t", "step_start": "step_start", "step_end": "step_end", "tool": "tool", "delta": "delta", "wait": "wait", "err": "err", "sys": "sys"}

// Run collects every second until ctx ends.
func (c *Collector) Run(ctx context.Context) {
	every := c.Every
	if every == 0 {
		every = tickEvery
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		c.Once(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once makes one pass over the runs that have lines to collect.
func (c *Collector) Once(ctx context.Context) {
	rows, err := c.DB.Query(ctx, `SELECT id, container_name, log_offset, EXISTS (SELECT 1 FROM ao.chats ch WHERE ch.id=runs.chat_id AND ch.project_id IS NOT NULL) FROM ao.runs WHERE log_deleted_at IS NULL AND (status IN ('starting','running') OR ended_at > now() - $1::interval) ORDER BY id DESC LIMIT $2`, grace.String(), perPass)
	if err != nil {
		return
	}
	type job struct {
		id   int64
		name string
		off  int64
		mask bool // a session about a project: Mask is applied
	}
	var jobs []job
	for rows.Next() {
		var j job
		if rows.Scan(&j.id, &j.name, &j.off, &j.mask) == nil {
			jobs = append(jobs, j)
		}
	}
	rows.Close()
	for _, j := range jobs {
		var mask func([]byte) []byte
		if j.mask {
			mask = c.Mask
		}
		c.collect(ctx, j.id, j.name, j.off, mask)
	}
}

func (c *Collector) collect(ctx context.Context, id int64, name string, off int64, mask func([]byte) []byte) {
	tree, err := agentfs.Open(filepath.Join(c.RunDir, name, "outbox"))
	if err != nil {
		return
	}
	defer tree.Close()
	// One byte before the offset says whether this read starts inside a line: the offset always follows a newline, except after a line longer than one read, whose head is already a row.
	start, extra := off, int64(0)
	if off > 0 {
		start, extra = off-1, 1
	}
	b, err := tree.ReadAt("events.jsonl", start, int64(chunk)+extra)
	if err != nil || int64(len(b)) <= extra {
		return
	}
	var skipped int64 // bytes of the rest of a long line, which have no row
	if extra == 1 && b[0] != '\n' {
		i := strings.IndexByte(string(b[1:]), '\n')
		if i < 0 {
			i = len(b) - 1 // all of it is the long line's rest; its newline is still to come
		} else {
			i++ // the newline itself
		}
		skipped, b = int64(i), b[1+i:]
	} else {
		b = b[extra:]
	}
	consumed := skipped
	if end := strings.LastIndexByte(string(b), '\n'); end >= 0 {
		consumed += int64(end + 1)
		b = b[:end]
	} else if len(b) == chunk {
		consumed += int64(len(b)) // a line longer than one read: its start is one row (parse cuts it), its rest is skipped above on the next passes
	} else {
		b = nil // no whole line yet
		if consumed == 0 {
			return
		}
	}
	tx, err := c.DB.Begin(ctx)
	if err != nil {
		return
	}
	defer tx.Rollback(ctx)
	var cur int64
	var gone bool
	// the mark is read under the row lock: a session deleted since the list above was read takes no line more
	if tx.QueryRow(ctx, `SELECT log_offset, log_deleted_at IS NOT NULL FROM ao.runs WHERE id=$1 FOR UPDATE`, id).Scan(&cur, &gone) != nil || gone || cur != off {
		return // another pass moved on
	}
	var seq int64
	tx.QueryRow(ctx, `SELECT coalesce(max(seq),0) FROM ao.log_lines WHERE run_id=$1`, id).Scan(&seq)
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		kind, text := parse(line)
		if mask != nil {
			text = string(mask([]byte(text)))
		}
		if utf8.RuneCountInString(text) > lineMax { // cut after the mask: a token the cut goes through no longer has its shape
			text = string([]rune(text)[:lineMax]) + "..."
		}
		seq++
		if _, err := tx.Exec(ctx, `INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,$2,$3,$4)`, id, seq, kind, text); err != nil {
			return
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.runs SET log_offset=log_offset+$2 WHERE id=$1`, id, consumed); err != nil {
		return
	}
	tx.Commit(ctx)
}

// parse turns one line of events.jsonl into a kind of log_lines and its text. A line that is not an event is kept as plain text: the log never drops what the agent side wrote.
func parse(line string) (kind, text string) {
	var ev struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	kind, text = "t", line
	if json.Unmarshal([]byte(line), &ev) == nil && ev.Kind != "" {
		if k, ok := kinds[ev.Kind]; ok {
			kind = k
		}
		text = ev.Text
	}
	text = strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), "?")
	return kind, text
}

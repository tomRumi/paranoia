package tools

import (
	"agent_orchestrator/pkg/cut"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/redact"
)

// query_db is the deputy-owner's read-only SQL. The boundary is the database's, not this file's: the text runs inside ao.deputy_query (ops/config-export-query-role.sql), a SECURITY
// DEFINER function owned by the role ao_query, which may read the non-secret columns of ao and nothing else, and which a query cannot leave. What this file adds is the bounds:
//   - one statement that starts with SELECT or WITH, at most queryMaxRows rows (default queryDefaultRows) and queryMaxBytes of JSON, a read-only transaction, a statement_timeout and a
//     context deadline (Deps.QueryTimeout, default queryTimeout);
//   - its own connection, closed afterwards: a session setting or advisory lock a query made (set_config(..., false), pg_advisory_lock) cannot reach the app's pool;
//   - the answer goes through the same masks as read_journal's.
const (
	queryTimeout     = 10 * time.Second
	queryDefaultRows = 100
	queryMaxRows     = 200
	queryMaxBytes    = 64 << 10
)

var queryDesc = fmt.Sprintf("Run one read-only SELECT (or WITH ... SELECT) on the ao schema of Paranoia's database and get its rows as JSON: at most %d rows (the \"rows\" argument, default %d; the answer says when more existed), at most %d KB, %d seconds. "+
	"Secret columns are closed: password hashes, session and first-run tokens, the vault locations of secrets, the phone-push topic. Name the columns you need rather than *, and qualify tables as ao.cards. "+
	"Nothing can be written. Use it for what list_cards, get_card and get_health do not show: counts, joins, the history, run costs.", queryMaxRows, queryDefaultRows, queryMaxBytes>>10, int(queryTimeout/time.Second))

var queryStart = regexp.MustCompile(`(?i)^(select|with|values|table)\b`)

func (s *Server) queryDB(ctx context.Context, by deputy.Caller, args json.RawMessage) (string, error) {
	var in struct {
		SQL  string `json:"sql"`
		Rows int    `json:"rows"`
	}
	if err := decode(args, &in); err != nil {
		return "", err
	}
	q := strings.TrimRight(strings.TrimSpace(in.SQL), "; \t\r\n")
	if !queryStart.MatchString(q) {
		return "", fmt.Errorf("refused: query_db runs one SELECT (or WITH ... SELECT); got %q", clip(q, 60))
	}
	if in.Rows == 0 {
		in.Rows = queryDefaultRows
	}
	if in.Rows < 1 || in.Rows > queryMaxRows {
		return "", fmt.Errorf("refused: rows is 1 to %d, not %d", queryMaxRows, in.Rows)
	}
	if s.DB == nil {
		return "", fmt.Errorf("this server has no database")
	}
	limit := s.QueryTimeout
	if limit <= 0 {
		limit = queryTimeout
	}
	qctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	pc, err := s.DB.Acquire(qctx)
	if err != nil {
		return "", err
	}
	conn := pc.Hijack() // the pool does not get this connection back: it is closed below, with whatever the query set on it
	defer func() {
		c, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		conn.Close(c)
	}()
	tx, err := conn.BeginTx(qctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return "", err
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(qctx, fmt.Sprintf(`SET LOCAL statement_timeout = %d`, limit.Milliseconds())); err != nil {
		return "", err
	}
	var raw []byte
	if err := tx.QueryRow(qctx, `SELECT ao.deputy_query($1, $2, $3)`, q, in.Rows, queryMaxBytes).Scan(&raw); err != nil {
		return "", queryError(qctx, err, limit)
	}
	return string(s.scrub(raw)), nil
}

// queryError says in words why the database refused: a secret column, a timeout, or its own message (a syntax error, the size cap).
func queryError(ctx context.Context, err error, limit time.Duration) error {
	var pe *pgconn.PgError
	switch {
	case errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil || (errors.As(err, &pe) && pe.Code == "57014"):
		return fmt.Errorf("the query timed out after %s; narrow it (a WHERE, a LIMIT, fewer joins)", limit)
	case errors.As(err, &pe) && pe.Code == "42501":
		return fmt.Errorf("refused: %s. secret columns (password hashes, session and first-run tokens, vault locations, the push topic) and tables that are not listed are closed to query_db: name the columns you need instead of *", pe.Message)
	case errors.As(err, &pe):
		return fmt.Errorf("the database says: %s", pe.Message)
	}
	return err
}

// scrub is what every read tool's text goes through before the agent sees it: the values pkg/redact knows, this server's own token, and the shapes of secrets.
func (s *Server) scrub(b []byte) []byte {
	if s.Redact != nil {
		b, _ = s.Redact.Bytes(b)
	}
	b, _ = redact.New(*s.token.Load()).Bytes(b) // the server's own token, by value
	return RedactPatterns(b)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return cut.At(s, n) + "..."
}

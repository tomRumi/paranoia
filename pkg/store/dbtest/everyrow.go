package dbtest

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EveryRow is every row of every table of the test database, as text: for a test that searches the database for what must not be in it.
func EveryRow(t testing.TB, ctx context.Context, pool *pgxpool.Pool) string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT format('%I.%I', schemaname, tablename) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog','information_schema')`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, name := range tables {
		var text string
		if err := pool.QueryRow(ctx, `SELECT coalesce(string_agg(row_to_json(x)::text, E'\n'), '') FROM `+name+` x`).Scan(&text); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		all.WriteString(text + "\n")
	}
	return all.String()
}

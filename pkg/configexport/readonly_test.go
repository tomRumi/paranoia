package configexport

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// config-backend: the export reads in a transaction that cannot write, whatever it is pointed at (the live database included): a write inside it is refused by Postgres.
func TestConfigBackendExportCannotWrite(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	err = readOnly(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO ao.settings(key,value) VALUES ('written_by_export','true')`)
		return err
	})
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "25006" { // read_only_sql_transaction
		t.Fatalf("a write inside the export's transaction was not refused as read-only: %v", err)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.settings WHERE key='written_by_export'`).Scan(&n)
	if n != 0 {
		t.Fatal("the write landed")
	}
}

package configexport

import (
	"context"
	"errors"
	"os"
	"regexp"
	"sort"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// config-backend: the role the live export runs as (ops/config-export-role.sql) may SELECT exactly the tables the export reads and nothing else: the export works as ao_export, a
// write is refused by the grants (not by a read-only setting), and ao.users cannot be read.
func TestConfigBackendExportRoleReadsOnlyConfig(t *testing.T) {
	ctx := context.Background()
	dsn := dbtest.New(t)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	sql, err := os.ReadFile("../../ops/config-export-role.sql")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // a second run changes nothing
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %d of config-export-role.sql: %v", i+1, err)
		}
	}
	read := map[string]bool{}
	for _, q := range queries {
		for _, m := range regexp.MustCompile(`\bao\.([a-z_0-9]+)`).FindAllStringSubmatch(q, -1) {
			read[m[1]] = true
		}
	}
	rows, err := pool.Query(ctx, `SELECT c.relname, has_table_privilege('ao_export', c.oid, 'SELECT'), has_any_column_privilege('ao_export', c.oid, 'SELECT'),
		has_table_privilege('ao_export', c.oid, 'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname='ao' AND c.relkind IN ('r','v','m','p') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var granted []string
	for rows.Next() {
		var name string
		var sel, anyCol, write bool
		if err := rows.Scan(&name, &sel, &anyCol, &write); err != nil {
			t.Fatal(err)
		}
		if sel != read[name] || anyCol != read[name] {
			t.Errorf("ao_export SELECT on ao.%s = %v (any column %v), want %v (the export reads it: %v)", name, sel, anyCol, read[name], read[name])
		}
		if write {
			t.Errorf("ao_export may write ao.%s", name)
		}
		if sel {
			granted = append(granted, name)
		}
	}
	rows.Close()
	sort.Strings(granted)
	t.Logf("ao_export reads %v", granted)

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `SET ROLE ao_export`); err != nil {
		t.Fatal(err)
	}
	if _, err := Export(ctx, conn); err != nil {
		t.Errorf("the export as ao_export: %v", err)
	}
	for _, s := range []string{`INSERT INTO ao.settings(key,value) VALUES ('by_export','true')`, `UPDATE ao.agents SET role_summary='x'`, `SELECT count(*) FROM ao.users`, `SELECT count(*) FROM ao.runs`} {
		_, err := conn.Exec(ctx, s)
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "42501" { // insufficient_privilege: refused by the grants
			t.Errorf("%s as ao_export: want permission denied (42501), got %v", s, err)
		}
	}
}

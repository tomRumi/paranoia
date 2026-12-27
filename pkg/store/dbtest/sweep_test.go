package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

// What a killed test process leaves (a template nobody holds and the databases named after it) goes with the next New, however young.
func TestASweepDropsWhatADeadProcessLeft(t *testing.T) {
	New(t) // skips or fails without a database
	ctx := context.Background()
	c, err := pgx.Connect(ctx, os.Getenv("AO_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	b := make([]byte, 5) // two checks may run this on one server at once
	rand.Read(b)
	db, tpl := "t_"+hex.EncodeToString(b), "tp_"+hex.EncodeToString(b)
	for _, q := range []string{`CREATE DATABASE ` + db, `COMMENT ON DATABASE ` + db + ` IS 'dbtest 4000000000 ` + tpl + `'`, `CREATE DATABASE ` + tpl} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	New(t)
	// Another package's test process on this server may have taken the pair first and still be dropping it: its lock is free when it is done.
	if _, err := c.Exec(ctx, `SELECT pg_advisory_lock($1::int, hashtext($2))`, templateLock, tpl); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_database WHERE datname IN ($1, $2)`, db, tpl).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d of the dead process's two databases are still there (%v)", left, err)
	}
}

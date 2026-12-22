// Package store opens the database and applies the numbered migrations.
// Connections go by Unix socket with peer authentication: the OS user is the database role.
package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultDSN is the socket connection; user defaults to the OS user (peer auth).
const DefaultDSN = "host=/var/run/postgresql dbname=agent_orchestrator"

const lockID = 727001 // advisory lock: one migrator at a time

// Open returns a pool.
func Open(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	if dsn == "" {
		dsn = DefaultDSN
	}
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := p.Ping(ctx); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

type migration struct {
	version int
	name    string
}

// Known returns the migrations in files, sorted, and the highest version.
func Known(files fs.FS) ([]migration, int, error) {
	ents, err := fs.ReadDir(files, ".")
	if err != nil {
		return nil, 0, err
	}
	var ms []migration
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, ".sql") {
			continue
		}
		v, err := strconv.Atoi(strings.SplitN(n, "_", 2)[0])
		if err != nil {
			return nil, 0, fmt.Errorf("migration %q: name must start with a number", n)
		}
		ms = append(ms, migration{v, n})
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].version < ms[j].version })
	for i := 1; i < len(ms); i++ { // two files with one number would both claim one schema version (branches merged with clashing numbers)
		if ms[i].version == ms[i-1].version {
			return nil, 0, fmt.Errorf("migrations %q and %q have the same number %d: renumber one above the highest", ms[i-1].name, ms[i].name, ms[i].version)
		}
	}
	top := 0
	if len(ms) > 0 {
		top = ms[len(ms)-1].version
	}
	return ms, top, nil
}

// SchemaVersion reads the version in the database; 0 when the schema does not exist yet.
func SchemaVersion(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (int, error) {
	var reg *string
	if err := q.QueryRow(ctx, `SELECT to_regclass('ao.schema_version')::text`).Scan(&reg); err != nil {
		return 0, err
	}
	if reg == nil {
		return 0, nil
	}
	var v int
	err := q.QueryRow(ctx, `SELECT coalesce(max(version),0) FROM ao.schema_version`).Scan(&v)
	return v, err
}

type querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// ErrSchemaGap is returned when a migration file at or below the database version was never applied there.
var ErrSchemaGap = errors.New("migration file(s) numbered at or below the database version were never applied")

// checkGaps compares the SET of applied versions (ao.schema_version has one row per applied migration) with the known files.
// Migrate applies only versions above the highest one, so a file merged later with a lower number would be skipped silently.
func checkGaps(ctx context.Context, q querier, ms []migration, cur int) error {
	if cur == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `SELECT version FROM ao.schema_version`)
	if err != nil {
		return err
	}
	have := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return err
		}
		have[v] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var missing []string
	for _, m := range ms {
		if m.version <= cur && !have[m.version] {
			missing = append(missing, m.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: database is at version %d but never applied %s; refusing to run. Renumber each file above %d, or apply it by hand and insert its row into ao.schema_version", ErrSchemaGap, cur, strings.Join(missing, ", "), cur)
	}
	return nil
}

// Migrate applies every migration newer than the database, each in its own transaction, as role
// ao_owner. A migration that fails halfway rolls back whole. Returns the versions applied.
func Migrate(ctx context.Context, dsn string, files fs.FS) ([]int, error) {
	if dsn == "" {
		dsn = DefaultDSN
	}
	ms, top, err := Known(files)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockID); err != nil {
		return nil, err
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockID)
	if _, err := conn.Exec(ctx, `SET ROLE ao_owner`); err != nil {
		return nil, fmt.Errorf("cannot become ao_owner (is this the ao_app OS user?): %w", err)
	}
	cur, err := SchemaVersion(ctx, conn)
	if err != nil {
		return nil, err
	}
	if cur > top {
		if _, err := SchemaAhead(ctx, conn, top); err != nil {
			return nil, err
		}
	}
	if err := checkGaps(ctx, conn, ms, cur); err != nil {
		return nil, err
	}
	var applied []int
	for _, m := range ms {
		if m.version <= cur {
			continue
		}
		body, err := fs.ReadFile(files, m.name)
		if err != nil {
			return applied, err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return applied, err
		}
		if _, err := tx.Exec(ctx, string(body)); err != nil {
			tx.Rollback(ctx)
			return applied, fmt.Errorf("migration %s failed, rolled back whole: %w", m.name, err)
		}
		// the row records the file's compat (its "-- compat: " line) once the column exists (0720); before that every row is history and counts as breaking (the column's default)
		has, err := hasCompat(ctx, tx)
		if err == nil && has {
			_, err = tx.Exec(ctx, `INSERT INTO ao.schema_version(version, compat) VALUES ($1, $2)`, m.version, compatOf(body))
		} else if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO ao.schema_version(version) VALUES ($1)`, m.version)
		}
		if err != nil {
			tx.Rollback(ctx)
			return applied, err
		}
		if err := tx.Commit(ctx); err != nil {
			return applied, err
		}
		applied = append(applied, m.version)
	}
	return applied, nil
}

// ErrSchemaNewer is returned when the database is ahead of this binary.
var ErrSchemaNewer = errors.New("database schema is newer than this binary")

func newerErr(db, bin int) error {
	return fmt.Errorf("%w: database is at version %d, this binary knows up to %d; refusing to run (roll forward the binary or restore the database)", ErrSchemaNewer, db, bin)
}

// Compat is a migration file's header line: additive = the binary before it can still read the schema (only new nullable or defaulted columns, tables and indexes; nothing
// dropped, renamed or retyped), breaking = it cannot. A file without the line is breaking (the files up to 0713 are history; ci/gates/migration-compat.sh holds every later one to it).
const (
	CompatAdditive = "-- compat: additive"
	CompatBreaking = "-- compat: breaking"
)

func compatOf(body []byte) string {
	for _, l := range strings.Split(string(body), "\n") {
		if strings.TrimRight(l, " \r") == CompatAdditive {
			return "additive"
		}
	}
	return "breaking"
}

// hasCompat says whether ao.schema_version has its compat column yet (migration 0720).
func hasCompat(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (bool, error) {
	var has bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'ao' AND table_name = 'schema_version' AND column_name = 'compat')`).Scan(&has)
	return has, err
}

// SchemaAhead counts the applied migrations above top (the binary's newest), and refuses (ErrSchemaNewer, naming them) when one of them is not additive: the binary before an
// additive migration reads the schema it leaves, so a rollback of the binary alone is safe (LLD 5.2); after a breaking one only the pre-deploy backup is.
func SchemaAhead(ctx context.Context, q querier, top int) (int, error) {
	has, err := hasCompat(ctx, q)
	if err != nil {
		return 0, err
	}
	sel := `SELECT version, 'breaking' FROM ao.schema_version WHERE version > $1 ORDER BY version`
	if has {
		sel = `SELECT version, compat FROM ao.schema_version WHERE version > $1 ORDER BY version`
	}
	rows, err := q.Query(ctx, sel, top)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n, db := 0, top
	var breaking []string
	for rows.Next() {
		var v int
		var c string
		if err := rows.Scan(&v, &c); err != nil {
			return 0, err
		}
		n, db = n+1, v
		if c != "additive" {
			breaking = append(breaking, strconv.Itoa(v))
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(breaking) > 0 {
		return 0, fmt.Errorf("%w (breaking: %s)", newerErr(db, top), strings.Join(breaking, ", "))
	}
	return n, nil
}

// CheckCompatible refuses to run on a schema that is older than the binary expects, or newer by a migration that is not additive (SchemaAhead).
func CheckCompatible(ctx context.Context, p *pgxpool.Pool, files fs.FS) error {
	_, top, err := Known(files)
	if err != nil {
		return err
	}
	v, err := SchemaVersion(ctx, p)
	if err != nil {
		return err
	}
	if v > top {
		if _, err := SchemaAhead(ctx, p, top); err != nil {
			return err
		}
	}
	if v < top {
		return fmt.Errorf("database schema is at version %d, this binary needs %d: run `ao migrate`", v, top)
	}
	ms, _, _ := Known(files)
	return checkGaps(ctx, p, ms, v)
}

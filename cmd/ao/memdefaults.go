package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"agent_orchestrator/pkg/memory"

	"github.com/jackc/pgx/v5/pgxpool"
)

// sowDefaults adds the default notes (seed/shared/defaults) to the shared namespace once per install. The record that it was done is an ao.history row, written only after every note
// was learned, so a sowing that broke off is run again whole (learn is idempotent on the text). After that the notes are the owner's: a retired one stays retired.
func sowDefaults(ctx context.Context, db *pgxpool.Pool, call memory.Call, seedDir string) (string, error) {
	var done bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.history WHERE kind='config' AND action='memory.defaults')`).Scan(&done); err != nil {
		return "", err
	}
	if done {
		return "default notes were sown before: left as they are", nil
	}
	dir := filepath.Join(seedDir, "shared", "defaults")
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return "no default notes in the seed: nothing to sow", nil
	}
	notes, err := memory.ReadNotes(dir)
	if err != nil {
		return "", err
	}
	if err := memory.Sow(call, memory.Shared, notes); err != nil {
		return "", err
	}
	summary := fmt.Sprintf("default notes added to the shared memory: %d", len(notes))
	if _, err := db.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary) VALUES ((SELECT id FROM ao.actors WHERE name='system' LIMIT 1),'config','memory.defaults',$1)`, summary); err != nil {
		return "", err
	}
	return summary, nil
}

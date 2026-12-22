package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/web/core"
)

// recordChange writes, once per run, the product's own record of the changed files: the card's branch against main, read from the bare repository (evidence kind branch_diff, made by the system
// actor; attach_evidence cannot write that kind). A tester's pass on a project of the evidence kind files rests on it (pkg/proof), not on a diff the agent wrote. A card with no change says so in words.
// The launcher asks it once the broker holds the run's grant (launcher.Walls.Record), so the list of the diff's files is cleaned of the run's secrets as it is kept (recordFiles).
func recordChange(ctx context.Context, pool *pgxpool.Pool, gs *gitsync.Store, clean core.Redactor, sp contract.WakeSpec) error {
	var have bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.evidence e JOIN ao.runs r ON r.id=e.run_id WHERE r.run_key=$1 AND e.kind='branch_diff')`, sp.RunKey).Scan(&have); err != nil {
		return err
	}
	if !have {
		diff, err := changeText(ctx, gs, sp.Project, sp.CardKey)
		if err != nil {
			return err
		}
		if err := insertChange(ctx, pool, sp.RunKey, "Changed files: the card branch against main (recorded by the product)", diff); err != nil {
			return err
		}
	}
	return recordFiles(ctx, pool, clean, sp.RunKey)
}

// changeText is the product's reading of the card's branch against main: the diff, or the sentence that says there is none to read (no repository) or nothing in it (the branch is main).
func changeText(ctx context.Context, gs *gitsync.Store, project, cardKey string) (string, error) {
	if gs == nil {
		return evidence.NoRepositoryText, nil
	}
	if _, ok := gs.Repo(project); !ok {
		return evidence.NoRepositoryText, nil
	}
	diff, err := gs.Diff(ctx, project, cardKey)
	if err != nil {
		return "", fmt.Errorf("the changed files of %s cannot be read from the project repository: %w", cardKey, err)
	}
	if strings.TrimSpace(diff) == "" {
		diff = evidence.NoChange(gitsync.Branch(cardKey))
	}
	return diff, nil
}

func insertChange(ctx context.Context, pool *pgxpool.Pool, runKey, title, diff string) error {
	_, err := pool.Exec(ctx, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by)
		SELECT r.card_id, r.id, 'branch_diff', $3, $2, (SELECT id FROM ao.actors WHERE name='system')
		FROM ao.runs r WHERE r.run_key=$1 AND r.card_id IS NOT NULL`, runKey, diff, title)
	return err
}

// recordChangeAfter is the same reading taken when a read-write run has ended and its work is back in the repository (workBack): the record made when the run started cannot show what the run did, and the
// gate that asks for a diff (pkg/evidence) judges the card by the newest one. Written only when it differs from the run's newest record, so a run that changed nothing adds nothing.
func recordChangeAfter(ctx context.Context, pool *pgxpool.Pool, gs *gitsync.Store, clean core.Redactor, runKey, project, cardKey string) error {
	diff, err := changeText(ctx, gs, project, cardKey)
	if err != nil {
		return err
	}
	var last string
	err = pool.QueryRow(ctx, `SELECT coalesce(e.body,'') FROM ao.evidence e JOIN ao.runs r ON r.id=e.run_id WHERE r.run_key=$1 AND e.kind='branch_diff' ORDER BY e.id DESC LIMIT 1`, runKey).Scan(&last)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil && last == diff {
		return nil
	}
	if err := insertChange(ctx, pool, runKey, "Changed files: the card branch against main, after the run (recorded by the product)", diff); err != nil {
		return err
	}
	return recordFiles(ctx, pool, clean, runKey)
}

// recordFiles keeps the file list of the run's branch_diff record (ao.evidence_files), cleaned of the run's secrets by the broker, so that the card page lists it without loading the
// diff or asking the broker on every view. When the broker cannot clean it, nothing is kept and the next Prepare of the run tries again; the card page says the list is not recorded.
// With no redactor (an instance without a broker) the list is kept as it is, as the pages show text then.
func recordFiles(ctx context.Context, pool *pgxpool.Pool, clean core.Redactor, runKey string) error {
	var id int64
	var body string
	err := pool.QueryRow(ctx, `SELECT e.id, coalesce(e.body,'') FROM ao.evidence e JOIN ao.runs r ON r.id=e.run_id WHERE r.run_key=$1 AND e.kind='branch_diff'
		AND NOT EXISTS (SELECT 1 FROM ao.evidence_files f WHERE f.evidence_id=e.id) ORDER BY e.id LIMIT 1`, runKey).Scan(&id, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	n, files := diffFiles(body)
	if clean != nil && len(files) > 0 {
		out, err := clean.Redact(ctx, runKey, []byte(strings.Join(files, "\x00")))
		if back := strings.Split(string(out), "\x00"); err == nil && len(back) == len(files) {
			files = back
		} else {
			log.Printf("walls: the file list of the changed files of run %s is not kept: the broker could not clean it (%v)", runKey, err)
			return nil
		}
	}
	_, err = pool.Exec(ctx, `INSERT INTO ao.evidence_files(evidence_id, n, files) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, id, n, files)
	return err
}

var diffHead = regexp.MustCompile(`(?m)^diff --git a/(.*?) b/`)

// diffFiles names the files of a diff: how many, and the first seven. A record that is no diff (a sentence saying why there is none) gives n 0 and its first line, cut to 200 characters.
func diffFiles(body string) (int, []string) {
	m := diffHead.FindAllStringSubmatch(body, -1)
	if len(m) == 0 {
		first, _, _ := strings.Cut(body, "\n")
		if r := []rune(first); len(r) > 200 {
			first = string(r[:200]) // whole characters: the database takes only valid text
		}
		return 0, []string{first}
	}
	files := make([]string, 0, 7)
	for _, x := range m[:min(len(m), 7)] {
		files = append(files, x[1])
	}
	return len(m), files
}

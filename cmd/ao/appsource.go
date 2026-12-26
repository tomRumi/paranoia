package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/gitsync"
)

// releaseDir is where root keeps the releases, <releaseDir>/<commit>/ (ops/release-recv.sh).
const releaseDir = "/usr/local/lib/paranoia"

// lookWait is the longest a turn waits for a project's code host.
const lookWait = 30 * time.Second

const openWebWords = "this agent has open web access, so it gets no project code: code and the open web never meet"

// lookLife is the app's life once serve has set it: a fetch a turn stopped waiting for ends with it.
var lookLife = context.Background()

// workOf is the walled launcher's Work step for a card's run: its clone on the card's branch (gitsync Prepare). A run with no card gets its /work from looker.
func workOf(gs *gitsync.Store) func(context.Context, contract.WakeSpec, string) (head, notice string, err error) {
	return func(ctx context.Context, sp contract.WakeSpec, work string) (head, notice string, err error) {
		if sp.Project == "" && sp.CardKey == "" {
			return "", "", nil
		}
		head, err = gs.Prepare(ctx, sp.Project, sp.CardKey, work, sp.Mode == "ro")
		return head, "", err
	}
}

// looker is the walled launcher's Look step: what a run with no card (a chat turn, a deputy check) finds in /work and /paranoia, both read-only. /work is the code of the one project the run is
// about. The deputy-owner, on every run, also gets Paranoia's own source, the release the app runs, in /paranoia. Nothing here stops a run over source it cannot show: the run is told why.
type looker struct {
	pool               *pgxpool.Pool
	gs                 *gitsync.Store // nil: this box keeps no repositories
	life               context.Context
	releases, revision string
	wait               time.Duration
}

func (l *looker) look(ctx context.Context, sp contract.WakeSpec, ws string) (*contract.Look, string, error) {
	var agent, slug string
	var web bool
	var chatID *int64
	var runID int64
	err := l.pool.QueryRow(ctx, `SELECT r.id, a.name, av.open_web, r.chat_id, coalesce(p.slug,'')
		FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id JOIN ao.agent_versions av ON av.id=r.agent_version_id LEFT JOIN ao.chats ch ON ch.id=r.chat_id
		LEFT JOIN ao.projects p ON p.id=coalesce(ch.project_id, ch.runs_project_id, (SELECT c.project_id FROM ao.deputy_checks d JOIN ao.cards c ON c.id=d.card_id WHERE d.run_id=r.id LIMIT 1))
		WHERE r.run_key=$1`, sp.RunKey).Scan(&runID, &agent, &web, &chatID, &slug)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, "", fmt.Errorf("the run cannot be read: %w", err)
	}
	look := &contract.Look{}
	var notices []string
	if agent == deputy.Agent {
		if dir, ok := l.release(); ok {
			look.Paranoia, look.ParanoiaCommit = dir, l.revision
		} else {
			notices = append(notices, chat.SourceLine+" this box has no release folder of the running version (commit "+l.revision[:min(12, len(l.revision))]+"), so there is no /paranoia.")
		}
	}
	if sp.Project != "" || sp.CardKey != "" { // a card's run keeps its own clone in /work
		if look.Paranoia == "" {
			return nil, "", nil
		}
		return look, "", nil
	}
	code := filepath.Join(ws, "code") // no run ever has a writable mount of it
	look.Work = filepath.Join(code, "_none")
	if err := os.MkdirAll(look.Work, 0o700); err != nil {
		return nil, "", err
	}
	switch {
	case slug == "":
		look.Words = "/work is empty: this turn is about no project."
	case web && agent != deputy.Agent:
		look.Words = "/work is empty: " + openWebWords + "."
		line := chat.SourceLine + " " + openWebWords + "."
		var said bool // once for a chat; this run's own line does not count, so preparing it again says it again
		if chatID != nil {
			if err := l.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.messages WHERE chat_id=$1 AND role='system' AND body=$2 AND run_id IS DISTINCT FROM $3)`, *chatID, line, runID).Scan(&said); err != nil {
				return nil, "", err
			}
		}
		if !said {
			notices = append(notices, line)
		}
	case l.gs == nil:
		look.Words = "/work is empty: this box keeps no repositories."
	default:
		notice := l.code(ctx, slug, code, look)
		if notice != "" {
			notices = append(notices, notice)
		}
	}
	look.Changed = changedLook(filepath.Join(code, "_shown"), sp.RunKey, look.Words+"|"+look.ParanoiaCommit)
	return look, strings.Join(notices, " "), nil
}

// code fills look with the project's code and returns the line the thread is told, "" when all is well.
func (l *looker) code(ctx context.Context, slug, code string, look *contract.Look) (notice string) {
	dir := filepath.Join(code, slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		look.Words = "/work is empty: its folder cannot be made."
		return chat.SourceLine + " " + err.Error()
	}
	commit, stale, err := l.gs.Look(ctx, l.life, slug, dir, l.wait)
	why := func(e error) string {
		said, _ := chat.Cut(chat.Text(e.Error()), 300)
		return said
	}
	switch {
	case err != nil:
		log.Printf("walls: the code of %s is not shown: %v", slug, err)
		os.RemoveAll(dir) // it may be half made; only the git helper wrote it
		look.Words = "/work is empty: the code of the project " + slug + " could not be fetched: " + why(err)
		return chat.SourceLine + " " + look.Words
	case commit == "":
		look.Words = "/work is empty: the project " + slug + " keeps no repository."
		return ""
	}
	look.Work, look.Project = dir, slug
	look.Words = "/work holds the code of the project " + slug + " at commit " + commit[:12] + " of its base branch."
	if stale != nil {
		log.Printf("walls: the code of %s may be old: %v", slug, stale)
		look.Words += " It may be old: " + why(stale)
		return chat.SourceLine + " the newest code of " + slug + " could not be fetched, so /work may be old (commit " + commit[:12] + "): " + why(stale)
	}
	return ""
}

// release is the folder of the release this app runs, only when it says it is that commit.
func (l *looker) release() (string, bool) {
	if !gitsync.IsRevision(l.revision) {
		return "", false
	}
	dir := filepath.Join(l.releases, l.revision)
	b, err := os.ReadFile(filepath.Join(dir, "REVISION"))
	return dir, err == nil && strings.TrimSpace(string(b)) == l.revision
}

// changedLook records what this run is shown in file and says whether the run before in the workspace was shown something else. Asked again for one run, it answers the same.
func changedLook(file, runKey, now string) bool {
	b, _ := os.ReadFile(file)
	f := strings.SplitN(string(b), "\n", 3) // run, what it was shown, what the run before was shown
	before := ""
	switch {
	case len(f) == 3 && f[0] == runKey:
		before = f[2]
	case len(f) == 3:
		before = f[1]
	}
	now = strings.ReplaceAll(now, "\n", " ")
	if err := os.WriteFile(file, []byte(runKey+"\n"+now+"\n"+before), 0o600); err != nil {
		log.Printf("walls: what the run is shown is not recorded: %v", err)
	}
	return before != "" && before != now
}

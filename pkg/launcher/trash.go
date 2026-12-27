package launcher

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TrashKeep is how long a finished card's workspaces stay in trash/ before they are wiped (design 9.4: "go to trash/ after export of transcripts, wiped at 14 days"); sooner on a nearly full disk (cmd/ao/trash.go).
const TrashKeep = 14 * 24 * time.Hour

// trashFloor is how far back a day's date must be before its folder may go ahead of TrashKeep (cmd/ao trashEarly, a disk nearly full): today's and yesterday's stay, so everything has at least 24 hours.
const trashFloor = 48 * time.Hour

// TrashDays names the days in trash, oldest first: those past TrashKeep, and those old enough to go early. What is not a folder named as a date is neither.
func TrashDays(runDir string, now time.Time) (overdue, early []string, err error) {
	ents, err := os.ReadDir(filepath.Join(runDir, "trash")) // sorted by name, so by date
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	for _, e := range ents {
		t, perr := time.Parse("2006-01-02", e.Name())
		if perr != nil || !e.IsDir() {
			continue
		}
		switch age := now.Sub(t); {
		case age >= TrashKeep:
			overdue = append(overdue, e.Name())
		case age >= trashFloor:
			early = append(early, e.Name())
		}
	}
	return overdue, early, err
}

// WipeTrashDay deletes the trash of one day that TrashDays named.
func WipeTrashDay(runDir, day string) error { return wipe(filepath.Join(runDir, "trash"), day) }

// SweepWorkspaces moves the workspaces (<runDir>/ws-<card uid>-<agent>, one per agent per card) of the cards whose environments are over (Done; a subtask also needs its parent Done: cmd/ao endedCards) to <runDir>/trash/<date>/, and wipes what has been in trash longer than
// TrashKeep (on a disk nearly full the oldest days go sooner: TrashDays). The caches of a Done card's workspaces (cachePaths) are deleted at once, before the move, also in a workspace that stays and in one already in trash. The workspaces of a card stay where they are until it is Done: a send-back round, an answer and a Re-run all continue in them. A run's own directory (config, outbox: the transcript)
// is not a workspace and is not touched. untaken names the workspaces (by directory name) whose last rw run has no record that its work was taken back into the project's repository: such a
// workspace may hold the only copy of a commit, so it stays and is reported. One workspace that cannot be moved is reported and the sweep goes on; the error returned joins them. dry only
// reports. It returns one line per action.
func SweepWorkspaces(runDir string, doneUIDs []string, untaken map[string]bool, held func(ws string) bool, now time.Time, dry bool) ([]string, error) {
	var acts []string
	var errs []error
	for _, uid := range doneUIDs {
		pre := "ws-" + unsafeName.ReplaceAllString(uid, "_") + "-"
		ents, err := os.ReadDir(runDir)
		if err != nil {
			return acts, err
		}
		for _, e := range ents {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), pre) {
				continue
			}
			line, err := dropCachesUnless(held, runDir, e.Name(), dry) // a cache is not work: it goes although the workspace may stay, and a failed delete does not stop the move
			if line != "" {
				acts = append(acts, line)
			}
			if err != nil {
				acts = append(acts, err.Error())
				errs = append(errs, err)
			}
			if held != nil && held(e.Name()) {
				continue // the line above said so
			}
			if untaken[e.Name()] {
				acts = append(acts, fmt.Sprintf("workspace %s of a Done card STAYS: its work is not taken back into the project's repository", e.Name()))
				continue
			}
			acts = append(acts, fmt.Sprintf("workspace %s of a Done card to trash", e.Name()))
			if dry {
				continue
			}
			if err := toTrash(runDir, e.Name(), now); err != nil {
				acts = append(acts, fmt.Sprintf("workspace %s could not be moved: %v", e.Name(), err))
				errs = append(errs, err)
			}
		}
	}
	days, _ := os.ReadDir(filepath.Join(runDir, "trash"))
	for _, d := range days {
		t, err := time.Parse("2006-01-02", d.Name())
		if err != nil {
			continue
		}
		if now.Sub(t) < TrashKeep {
			ents, _ := os.ReadDir(filepath.Join(runDir, "trash", d.Name()))
			for _, e := range ents { // workspaces that went to trash with their caches
				if !e.IsDir() || !strings.HasPrefix(e.Name(), "ws-") {
					continue
				}
				line, err := dropCachesUnless(held, filepath.Join(runDir, "trash", d.Name()), e.Name(), dry)
				if line != "" {
					acts = append(acts, "in trash: "+line)
				}
				if err != nil {
					acts = append(acts, err.Error())
					errs = append(errs, err)
				}
			}
			continue
		}
		acts = append(acts, fmt.Sprintf("trash of %s wiped (older than %d days)", d.Name(), int(TrashKeep.Hours()/24)))
		if !dry {
			if err := wipe(filepath.Join(runDir, "trash"), d.Name()); err != nil {
				acts = append(acts, fmt.Sprintf("trash of %s could not be wiped: %v", d.Name(), err))
				errs = append(errs, err)
			}
		}
	}
	return acts, errors.Join(errs...)
}

// wipe deletes one day of trash, read-only directories included.
func wipe(trash, day string) error {
	root, err := os.OpenRoot(trash)
	if err != nil {
		return err
	}
	defer root.Close()
	return removeAll(root, day)
}

// toTrash moves a workspace to trash/<date>/. A name that is already there (an earlier sweep of the same day, a card that came back and finished again) never replaces what is in trash: the
// workspace goes to the first free name beside it.
func toTrash(runDir, name string, now time.Time) error {
	day := filepath.Join(runDir, "trash", now.UTC().Format("2006-01-02"))
	if err := os.MkdirAll(day, 0o700); err != nil {
		return err
	}
	dst := filepath.Join(day, name)
	for i := 2; ; i++ {
		if _, err := os.Lstat(dst); os.IsNotExist(err) {
			break
		}
		dst = filepath.Join(day, fmt.Sprintf("%s.%d", name, i))
	}
	if err := os.Rename(filepath.Join(runDir, name), dst); err != nil && !os.IsNotExist(err) { // gone already: another sweep (the Done one and the cadence's can overlap) moved it
		return err
	}
	return nil
}

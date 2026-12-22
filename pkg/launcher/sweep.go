package launcher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// RunState is what the database knows of one run directory's run.
type RunState struct {
	Ended   bool      // the run is over (its status is not starting or running)
	EndedAt time.Time // when
}

// Owners is who is still there to own a workspace: the cards and chats that exist, the Done cards whose environments are over, and the cards with a check run in flight.
type Owners struct {
	Cards map[string]bool // card uid -> the card exists
	Chats map[string]bool // chat id -> the chat exists
	Done  map[string]bool // card uid -> Done (and its parent too: cmd/ao endedCards)
	Busy  map[string]bool // card uid -> a deputy-owner check of it is running
}

// RunDirNames lists the directories of runDir that are a run's own: they hold what Prepare makes (config, inbox, outbox). A workspace (ws-), the trash and anything else is not one.
func RunDirNames(runDir string) []string {
	ents, _ := os.ReadDir(runDir)
	var out []string
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() || n == "trash" || strings.HasPrefix(n, "ws-") {
			continue
		}
		for _, sub := range []string{"outbox", "config"} {
			if st, err := os.Lstat(filepath.Join(runDir, n, sub)); err == nil && st.IsDir() {
				out = append(out, n)
				break
			}
		}
	}
	return out
}

// SweepRunDirs clears what the run directories of names no longer need. A run the database knows and that is over for minAge loses its config (AO wrote it; the run page reads the same
// text from the database) and keeps its inbox (what the run was given: the run page shows it) and its outbox (the transcript and the evidence) while the card or chat exists. A directory of
// no run the database knows, and older than minAge (a run's row is committed before its directory is made, so a young one is not an orphan), belongs to a card or chat that was deleted:
// it goes to trash/<date>/ like a workspace and is wiped there after TrashKeep, never deleted outright (it holds an outbox). A live run is never touched. One directory that
// cannot be cleaned is reported and the sweep goes on; the error returned joins them. dry only reports. It returns one line per directory touched.
func SweepRunDirs(runDir string, names []string, known map[string]RunState, now time.Time, minAge time.Duration, dry bool) ([]string, error) {
	var acts []string
	var errs []error
	do := func(line string, rm ...string) {
		acts = append(acts, line)
		if dry {
			return
		}
		for _, p := range rm {
			if err := os.RemoveAll(p); err != nil {
				acts = append(acts, fmt.Sprintf("%s could not be removed: %v", filepath.Base(p), err))
				errs = append(errs, err)
				return
			}
		}
	}
	trash := func(n string) {
		acts = append(acts, fmt.Sprintf("run directory %s of a deleted card or chat to trash", n))
		if dry {
			return
		}
		if err := toTrash(runDir, n, now); err != nil {
			acts = append(acts, fmt.Sprintf("run directory %s could not be moved: %v", n, err))
			errs = append(errs, err)
		}
	}
	for _, n := range names {
		d := filepath.Join(runDir, n)
		st, known := known[n]
		switch {
		case !known:
			if fi, err := os.Lstat(d); err == nil && now.Sub(fi.ModTime()) >= minAge {
				trash(n)
			}
		case st.Ended && now.Sub(st.EndedAt) >= minAge:
			var rm []string
			if _, err := os.Lstat(filepath.Join(d, "config")); err == nil {
				rm = append(rm, filepath.Join(d, "config"))
				do(fmt.Sprintf("run directory %s of an ended run: config removed, inbox and outbox kept", n), rm...)
			}
		}
	}
	return acts, errors.Join(errs...)
}

var wsOwner = regexp.MustCompile(`^ws-(?:chat-(\d+)|check-([0-9a-f-]{36})|([0-9a-f-]{36}))-`)

// SweepOwnerlessWorkspaces moves the workspaces whose owner is gone to trash/<date>/ (the sweep of trash wipes it after TrashKeep): the workspace of a card that was deleted, of a chat that
// was deleted, and a check workspace of a card that is deleted or Done with no check running. A chat that exists keeps its workspace: its /state is the session the next message
// resumes. A name this does not recognise stays. dry only reports.
func SweepOwnerlessWorkspaces(runDir string, o Owners, now time.Time, dry bool) ([]string, error) {
	ents, err := os.ReadDir(runDir)
	if err != nil {
		return nil, err
	}
	var acts []string
	var errs []error
	for _, e := range ents {
		m := wsOwner.FindStringSubmatch(e.Name())
		if !e.IsDir() || m == nil {
			continue
		}
		var why string
		switch {
		case m[1] != "" && !o.Chats[m[1]]:
			why = "its chat was deleted"
		case m[2] != "" && !o.Cards[m[2]]:
			why = "its card was deleted"
		case m[2] != "" && o.Done[m[2]] && !o.Busy[m[2]]:
			why = "its card is Done and the check has ended"
		case m[3] != "" && !o.Cards[m[3]]:
			why = "its card was deleted"
		default:
			continue
		}
		acts = append(acts, fmt.Sprintf("workspace %s to trash: %s", e.Name(), why))
		if dry {
			continue
		}
		if err := toTrash(runDir, e.Name(), now); err != nil {
			acts = append(acts, fmt.Sprintf("workspace %s could not be moved: %v", e.Name(), err))
			errs = append(errs, err)
		}
	}
	return acts, errors.Join(errs...)
}

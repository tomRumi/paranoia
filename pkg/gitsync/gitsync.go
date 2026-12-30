// Package gitsync is the product's side of how work moves between agents (design 9.4, backlog M5.3). The git commands live in ops/git/gitsync.sh, the one place besides the skills store that runs
// git, and it runs it only on the project's own bare repository and, for an agent's /work, inside a helper container with no network: never on the host in a tree an agent wrote (6.7).
// This package names the repository of a project, calls the script, and turns its "CONFLICT files" answer into an error that says which files.
// A project whose repository is on the code host (Remote: the project's connector config names it, LLD 4.2) keeps the bare repository as the host's working copy: before a wake main and
// the card's branch come from the host, after a take-back the card's branch goes to it. git talks to the host from here, on the bare repository only; the helper that reads or writes an
// agent's /work keeps no network.
package gitsync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"agent_orchestrator/pkg/boximages"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/redact"
)

// Store is where the projects' repositories live on this box.
type Store struct {
	Script string // ops/git/gitsync.sh as installed
	Dir    string // <Dir>/<project>.git
	Image  string // the container image with git that does the work in an agent's clone
	// Remote says whether a project's repository is on the code host, where, and with which token for this one call. nil, or ok false: the bare repository on this box is the
	// project's only one.
	Remote func(ctx context.Context, project string) (r Remote, ok bool, err error)

	mu       sync.Mutex
	fetching map[string]*viewFetch // the refresh of each project's view copy that is under way (view.go)
}

// Remote is a project's repository on the code host.
type Remote struct {
	URL   string // the clone address, https://host/owner/name.git
	Base  string // the host's branch merges go to, which the bare repository calls main; empty is main
	Token string // the bot's token, for one call: it reaches git through the environment (http.extraHeader), never a command line, and is taken out of any error text
	User  string // the user name sent with the token as HTTP basic (GitHub: x-access-token); "" = "Authorization: token <token>" (Forgejo)
}

// authHeader is the Authorization value git sends to the host for r.
func (r Remote) authHeader() string {
	if r.User != "" {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(r.User+":"+r.Token))
	}
	return "token " + r.Token
}

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// Repo is the bare repository of a project; ok is false when the project keeps no work in git (a project with no repository: /work is scratch, the work happens on the target through MCP).
func (s *Store) Repo(project string) (path string, ok bool) {
	if !slugRe.MatchString(project) {
		return "", false
	}
	p := filepath.Join(s.Dir, project+".git")
	_, err := os.Stat(filepath.Join(p, "HEAD"))
	return p, err == nil
}

// Branch is the branch of a card.
func Branch(cardKey string) string { return "card/" + cardKey }

// ConflictError says what stopped the work from being brought to an agent's clone: the files.
type ConflictError struct{ Files []string }

func (e *ConflictError) Error() string {
	return "the card's branch and this agent's own work disagree in: " + strings.Join(e.Files, ", ") + ". A person has to settle it (the files are in this agent's /work for the card)."
}

func (s *Store) run(ctx context.Context, args ...string) (string, int, error) {
	return s.runEnv(ctx, nil, args...)
}

// runEnv is run with env added to the script's environment.
func (s *Store) runEnv(ctx context.Context, env []string, args ...string) (string, int, error) {
	out, rc, err := s.runRaw(ctx, env, "", args...)
	return strings.TrimSpace(out), rc, err
}

// runRaw is the call itself: stdin is what the script reads, and the output comes back as it was written.
func (s *Store) runRaw(ctx context.Context, env []string, stdin string, args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Script, args...)
	// the script waits for its turn on the repository only until shortly before this, so that it says why instead of being killed
	deadline, _ := ctx.Deadline()
	cmd.Env = append(append(os.Environ(), env...), fmt.Sprintf("AO_GIT_DEADLINE=%d", deadline.Unix()))
	// The script starts children (the helper container's client, a fetch). When the time runs out the whole process group goes, not bash alone: nothing the script started may finish after
	// the caller has been told "not in time" (slice-5 recheck N4). WaitDelay bounds the wait for pipes a survivor might still hold.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	rc := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		rc = ee.ExitCode()
	}
	if err != nil && rc == 0 {
		return "", -1, fmt.Errorf("gitsync %s: %v", args[0], err)
	}
	if err != nil {
		return out.String(), rc, &scriptError{cmd: args[0], err: err, rc: rc, said: strings.TrimSpace(errb.String())}
	}
	return out.String(), 0, nil
}

// scriptError is a failed call of the script: what it said (stderr) and how it ended.
type scriptError struct {
	cmd  string
	err  error
	rc   int
	said string
}

func (e *scriptError) Error() string { return fmt.Sprintf("gitsync %s: %v: %s", e.cmd, e.err, e.said) }
func (e *scriptError) Unwrap() error { return e.err }

// exitAgentWork is the script's exit for work the agent left outside the card's branch (takeback): the agent's own doing, never the box's.
const exitAgentWork = 7

// AgentWorkError is a take-back that failed because of what the agent left in its /work: uncommitted or untracked files, commits on another branch, a copy that is no longer a git repository.
// The words are the script's own (they say what to do: commit on the card's branch). AgentFault is how the engine tells it from a take-back the box failed (the engine reads the method, not
// this package).
type AgentWorkError struct{ Words string }

func (e *AgentWorkError) Error() string    { return e.Words }
func (e *AgentWorkError) AgentFault() bool { return true }

// UnfitWorkError is a take-back that cannot succeed by being asked again: the copy is gone, or the card's branch has moved on. A new run of the agent is the way on, because Prepare pulls
// and merges first. Unfit is how the engine tells it (beside AgentFault above).
type UnfitWorkError struct{ Words string }

func (e *UnfitWorkError) Error() string { return e.Words }
func (e *UnfitWorkError) Unfit() bool   { return true }

// Init makes a project's repository (idempotent), the files of source as its first commit when it has none.
func (s *Store) Init(ctx context.Context, project, source string) error {
	if !slugRe.MatchString(project) {
		return fmt.Errorf("%q cannot name a repository", project)
	}
	args := []string{"init", filepath.Join(s.Dir, project+".git")}
	if source != "" {
		args = append(args, source)
	}
	_, _, err := s.run(ctx, args...)
	return err
}

// remote runs one of the script's commands that talk to the code host (pull before a wake, push after a take-back) for a project that has a Remote; for one without, nothing. branch is the
// card's branch; "" (a pull only) is main alone.
func (s *Store) remote(ctx context.Context, cmd, project, branch string) error {
	_, err := s.remoteAt(ctx, cmd, filepath.Join(s.Dir, project+".git"), project, branch)
	return err
}

// remoteAt is remote on the bare repository given; hosted says whether the project has a Remote at all.
func (s *Store) remoteAt(ctx context.Context, cmd, bare, project, branch string) (hosted bool, err error) {
	if s.Remote == nil {
		return false, nil
	}
	r, ok, err := s.Remote(ctx, project)
	if err != nil || !ok {
		return false, err
	}
	if !slugRe.MatchString(project) {
		return true, fmt.Errorf("%q cannot name a repository", project)
	}
	if err := checkRemoteURL(project, r.URL); err != nil {
		return true, err
	}
	auth := r.authHeader()
	env := []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: " + auth}
	if r.Base == "" {
		r.Base = "main"
	}
	if _, _, err = s.runEnv(ctx, env, cmd, bare, r.URL, branch, r.Base); err != nil {
		msg, _ := redact.New(r.Token, strings.TrimPrefix(strings.TrimPrefix(auth, "Basic "), "token ")).String(err.Error())
		if se := (*scriptError)(nil); errors.As(err, &se) && se.rc == exitDiverged {
			return true, &DivergedError{Words: msg}
		}
		return true, errors.New(msg)
	}
	return true, nil
}

// checkRemoteURL lets through only an address the bot token may travel to: https, or http to this machine itself (the code host on the loopback). Not file:, ext: or ssh: (the script
// allows the file protocol for the bare repository), and not http to another host, where the token would cross the network in clear.
func checkRemoteURL(project, raw string) error {
	u, err := url.Parse(raw)
	if err == nil && (u.Scheme == "https" || u.Scheme == "http" && isLoopback(u.Hostname())) && u.Host != "" {
		return nil
	}
	return fmt.Errorf("the code host address of %s must be https (http only for an address on this machine), not %q", project, raw)
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// imageErr turns exit 9 of the script (the helper's image is not on this box: nothing started, and nothing but building the image changes that) into a
// *boximages.MissingError; any other result is as it came.
func (s *Store) imageErr(rc int, err error) error {
	if err != nil && rc == 9 {
		return &boximages.MissingError{Ref: s.Image, Why: "the git helper needs it"}
	}
	return err
}

// Prepare brings an agent's clone (work) up to the card's branch before a wake. A conflict is a *ConflictError naming the files. readOnly (a run whose work is never taken back) puts the
// clone at the branch's commit, unless it holds uncommitted changes or commits the branch never had: those stay. head is that commit when the clone stands on it, else "": what the run is given to look at is then not known.
func (s *Store) Prepare(ctx context.Context, project, cardKey, work string, readOnly bool) (head string, err error) {
	err = s.remote(ctx, "pull", project, Branch(cardKey))
	if err != nil && strings.Contains(err.Error(), "have both moved on") && s.setAside(ctx, project, cardKey, work) {
		err = s.remote(ctx, "pull", project, Branch(cardKey))
	}
	if err != nil {
		return "", err
	}
	repo, ok := s.Repo(project)
	if !ok {
		return "", nil
	}
	args := []string{"prepare", repo, work, s.Image, Branch(cardKey)}
	if readOnly {
		args = append(args, "ro")
	}
	out, rc, err := s.run(ctx, args...)
	if rc == 3 {
		return "", &ConflictError{Files: strings.Fields(strings.TrimPrefix(out, "CONFLICT"))}
	}
	if err != nil || !commitRe.MatchString(out) {
		return "", s.imageErr(rc, err)
	}
	return out, nil
}

var commitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Head is the commit of the card's branch as the code host and this box have it now, main not brought in; "" when there is no branch or it holds nothing beyond main.
func (s *Store) Head(ctx context.Context, project, cardKey string) (string, error) {
	if err := s.remote(ctx, "pull", project, Branch(cardKey)); err != nil {
		return "", err
	}
	repo, ok := s.Repo(project)
	if !ok {
		return "", nil
	}
	out, _, err := s.run(ctx, "head", repo, Branch(cardKey))
	return out, err
}

// Unseen is the commits of head that whoever saw the commit seen has not seen, apart from clean merges of main; seen "" is nothing seen.
func (s *Store) Unseen(ctx context.Context, project, head, seen string) ([]contract.Commit, error) {
	repo, ok := s.Repo(project)
	if !ok {
		return nil, fmt.Errorf("%s has no repository to judge commit %s in", project, head)
	}
	out, _, err := s.run(ctx, "unseen", repo, head, seen)
	if err != nil || out == "" {
		return nil, err
	}
	var commits []contract.Commit
	for _, line := range strings.Split(strings.ToValidUTF8(out, "\uFFFD"), "\n") {
		// an empty subject leaves its tab to the trim of the output: every line is a commit, and none is left out
		f := append(strings.SplitN(line, "\t", 3), "", "")
		if !commitRe.MatchString(f[0]) {
			return nil, fmt.Errorf("gitsync unseen: %.200q is not a commit", line)
		}
		commits = append(commits, contract.Commit{SHA: f[0], Author: clip(f[1]), Subject: clip(f[2])})
	}
	return commits, nil
}

// clip bounds a text whoever pushed chose: it goes on the card page, its history and into a brief.
func clip(s string) string {
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}

// unpushed names the ref that keeps what a rejected push left on the box, one for each agent's copy of a card.
func unpushed(cardKey, work string) string {
	sum := sha256.Sum256([]byte(work))
	return fmt.Sprintf("refs/unpushed/%x/%s", sum[:8], Branch(cardKey))
}

// setAside drops the box's card branch when the host refused its push and this copy is the one it came from: the copy holds those commits, so the pull that follows takes the host's
// branch and Prepare merges it into them. The unpushed ref keeps them on the box as well. false: the box's branch is not that, and stays.
func (s *Store) setAside(ctx context.Context, project, cardKey, work string) bool {
	repo, ok := s.Repo(project)
	if !ok {
		return false
	}
	_, _, err := s.run(ctx, "setaside", repo, Branch(cardKey), unpushed(cardKey, work))
	return err == nil
}

// Forget drops the refs TakeBack kept for the cards that are done (by key) and names them; dry only names them.
func (s *Store) Forget(ctx context.Context, project string, done map[string]bool, dry bool) (gone []string, err error) {
	repo, ok := s.Repo(project)
	if !ok {
		return nil, nil
	}
	out, _, err := s.run(ctx, "kept", repo)
	if err != nil {
		return nil, err
	}
	for _, ref := range strings.Fields(out) {
		_, key, found := strings.Cut(ref, "/"+Branch(""))
		if !found || !done[key] {
			continue
		}
		if !dry {
			if _, _, err := s.run(ctx, "forget", repo, ref); err != nil {
				return gone, err
			}
		}
		gone = append(gone, ref)
	}
	return gone, nil
}

var revRe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// IsRevision says whether s names a commit by its hex id (a build that knows no revision says "unknown", which is none).
func IsRevision(s string) bool { return revRe.MatchString(s) }

// Snapshot fills the /work of a run that has no card (a chat, a check) with the project's files at commit rev, or at the host's main when rev is "": a read-only look at what the project is.
// Nothing of it is ever taken back (there is no TakeBack for it, no branch, no push), and the helper resets the tree every time, so what an agent wrote there does not stay. The clone in work
// stays between runs of the same workspace: a later run only moves the tree. The code host is asked (pull) only when rev is not already in the box's repository, or is "" (main moves). A project
// with no repository (no code host, none made on this box) leaves /work as it was. A rev the repository does not hold, also because the host could not be asked
// for it, is a *NoSourceError and leaves /work empty.
func (s *Store) Snapshot(ctx context.Context, project, rev, work string) error {
	if rev != "" && !IsRevision(rev) {
		return fmt.Errorf("%q is not a commit id", rev)
	}
	var pulled error
	if repo, ok := s.Repo(project); !ok || rev == "" || !s.has(ctx, repo, rev) {
		if pulled = s.remote(ctx, "pull", project, ""); pulled != nil && rev == "" {
			return pulled
		}
	}
	repo, ok := s.Repo(project)
	if !ok {
		if pulled != nil {
			return &NoSourceError{Project: project, Revision: rev, Why: pulled.Error()}
		}
		return nil
	}
	_, rc, err := s.run(ctx, "snapshot", repo, work, s.Image, rev)
	if err != nil && rc == exitNoRevision {
		ns := &NoSourceError{Project: project, Revision: rev}
		if pulled != nil {
			ns.Why = pulled.Error()
		}
		return ns
	}
	return s.imageErr(rc, err)
}

// exitNoRevision is snapshot's exit for a revision the repository does not hold; the script has emptied /work.
const exitNoRevision = 10

// NoSourceError is a source repository that cannot show the revision asked for. Why is the code host's failure when it could not be asked, else "".
type NoSourceError struct{ Project, Revision, Why string }

func (e *NoSourceError) Error() string {
	rev := e.Revision
	if len(rev) > 12 {
		rev = rev[:12]
	}
	w := "the project " + e.Project + " named as the source does not hold the running version " + rev
	if e.Why != "" {
		w += ", and asking its code host for it failed: " + e.Why
	}
	return w
}

// has says whether the box's repository holds the commit.
func (s *Store) has(ctx context.Context, repo, rev string) bool {
	_, _, err := s.run(ctx, "has", repo, rev)
	return err == nil
}

// TakeBack reads what the agent committed on the card's branch back into the repository, after a wake in rw mode, and sends the branch to the code host when the project has one. Work the agent left anywhere else (uncommitted or untracked files, commits on
// another branch) is an error whose words say so, never a quiet success: the engine blocks the card with it.
func (s *Store) TakeBack(ctx context.Context, project, cardKey, work string) error {
	_, err := s.takeBack(ctx, project, cardKey, work)
	return err
}

// TakeBackCommitted is TakeBack for a run that was ended and could not tidy up: what it committed on the card's branch is taken even when other work is left beside it, which left then says.
func (s *Store) TakeBackCommitted(ctx context.Context, project, cardKey, work string) (left string, err error) {
	return s.takeBack(ctx, project, cardKey, work, "committed")
}

// exitLeft is takeback's exit when the branch was taken and work is left beside it.
const exitLeft = 13

func (s *Store) takeBack(ctx context.Context, project, cardKey, work string, mode ...string) (left string, err error) {
	repo, ok := s.Repo(project)
	if !ok {
		return "", nil
	}
	if _, err := os.Lstat(work); errors.Is(err, fs.ErrNotExist) {
		return "", &UnfitWorkError{Words: "the agent's copy of the project is gone"}
	}
	_, rc, err := s.run(ctx, append([]string{"takeback", repo, work, s.Image, Branch(cardKey)}, mode...)...)
	var se *scriptError
	if rc == exitLeft && errors.As(err, &se) {
		left = se.said
	} else if err != nil {
		if rc == exitAgentWork && errors.As(err, &se) {
			return "", &AgentWorkError{Words: se.said}
		}
		if rc == 1 && errors.As(err, &se) && se.said == "" { // the script's `fetch -q` refuses a branch that is not a fast-forward with exit 1 and no word
			return "", &UnfitWorkError{Words: "the card branch in the project's repository has moved on since the agent's work"}
		}
		return "", s.imageErr(rc, err)
	}
	err = s.remote(ctx, "push", project, Branch(cardKey))
	if err != nil && strings.Contains(err.Error(), "! [rejected]") { // the host has commits this box has not; "[remote rejected]" (a hook, a protected branch) is the host's to fix
		if _, _, merr := s.run(ctx, "keep", repo, Branch(cardKey), unpushed(cardKey, work)); merr != nil {
			return "", errors.Join(err, merr)
		}
		return "", &UnfitWorkError{Words: "the code host has newer commits on the card branch: " + err.Error()}
	}
	return left, err
}

// exitDiverged is pull's exit when the card's branch moved both on the code host and on this box.
const exitDiverged = 8

// DivergedError is that state: a person has to settle it. Diverged is how the engine tells it from a host that did not answer.
type DivergedError struct{ Words string }

func (e *DivergedError) Error() string  { return e.Words }
func (e *DivergedError) Diverged() bool { return true }

// BaseConflictError says that main cannot be brought into the card's branch: the files. The engine reads ConflictFiles, not this package.
type BaseConflictError struct{ Files []string }

func (e *BaseConflictError) Error() string {
	return "main and the card's branch disagree in: " + strings.Join(e.Files, ", ")
}
func (e *BaseConflictError) ConflictFiles() []string { return e.Files }

// BaseUnnumberedError says that the update could not renumber the branch's new numbered files for certain (gitsync.sh renumber), in words. The engine reads Unnumbered.
type BaseUnnumberedError struct{ Why string }

func (e *BaseUnnumberedError) Error() string {
	return "main cannot be brought into the card's branch: " + e.Why
}
func (e *BaseUnnumberedError) Unnumbered() string { return e.Why }

// Update brings main into the card's branch, from the code host and back to it (never forced), and says where the branch now stands: head is "" when there is no branch or it holds nothing
// beyond main. base is the commit of main the update merged in, "" when the branch had all of main already; renamed is each numbered file that merge gave a new number, old name and new. A
// conflict is a *BaseConflictError, a number that cannot be given for certain a *BaseUnnumberedError, and the branch stays as it was.
func (s *Store) Update(ctx context.Context, project, cardKey string) (head, base string, renamed [][2]string, err error) {
	if err := s.remote(ctx, "pull", project, Branch(cardKey)); err != nil {
		return "", "", nil, err
	}
	repo, ok := s.Repo(project)
	if !ok {
		return "", "", nil, nil
	}
	out, rc, err := s.run(ctx, "update", repo, Branch(cardKey))
	switch {
	case rc == 3:
		return "", "", nil, &BaseConflictError{Files: strings.Split(strings.TrimPrefix(out, "CONFLICT\n"), "\n")}
	case rc == 12:
		return "", "", nil, &BaseUnnumberedError{Why: strings.TrimPrefix(out, "UNNUMBERED\n")}
	case err != nil || out == "":
		return "", "", nil, err
	}
	first, rest, _ := strings.Cut(out, "\n")
	head, base, _ = strings.Cut(first, " ")
	for _, l := range strings.Split(rest, "\n") {
		if old, now, ok := strings.Cut(l, "\t"); ok {
			renamed = append(renamed, [2]string{old, now})
		}
	}
	return head, strings.TrimSpace(base), renamed, s.remote(ctx, "push", project, Branch(cardKey))
}

// Diff is what the card's branch changes against the project's main, read from the bare repository: the product's own record of the changed files, not anything the agent wrote. A card with no
// branch yet, or a branch equal to main, has changed no file and the answer is "".
func (s *Store) Diff(ctx context.Context, project, cardKey string) (string, error) {
	repo, ok := s.Repo(project)
	if !ok {
		return "", nil
	}
	out, _, err := s.run(ctx, "diff", repo, Branch(cardKey))
	return strings.ToValidUTF8(out, "\uFFFD"), err // the cap may fall inside a letter, and a changed file need not be UTF-8
}

// Compare says which of the other cards change the same place as the first one, against main as the code host has it now (as this box has it when the host does not answer). The places
// go to the script on its standard input.
func (s *Store) Compare(ctx context.Context, project string, cards []contract.CardPlaces) (contract.Comparison, error) {
	var out contract.Comparison
	_ = s.remote(ctx, "pull", project, "")
	repo, ok := s.Repo(project)
	if !ok {
		return out, fmt.Errorf("%s has no repository to compare the places in", project)
	}
	var in strings.Builder
	for _, c := range cards {
		in.WriteString("C " + c.Key + "\x00")
		for _, p := range c.Places {
			fmt.Fprintf(&in, "P %d %d %s\x00", p.From, p.To, p.Path)
		}
	}
	said, _, err := s.runRaw(ctx, nil, in.String(), "compare", repo)
	if err != nil {
		return out, err
	}
	for _, line := range strings.Split(strings.ToValidUTF8(said, "\uFFFD"), "\n") {
		f := strings.SplitN(line, "\t", 3)
		switch {
		case len(f) == 2 && f[0] == "F":
			out.Folders = append(out.Folders, f[1])
		case len(f) == 3 && f[0] == "X":
			if c := (contract.Clash{Card: f[1], File: clip(f[2])}); !slices.Contains(out.Clashes, c) {
				out.Clashes = append(out.Clashes, c)
			}
		case line != "":
			return out, fmt.Errorf("gitsync compare: %.200q is not an answer", line)
		}
	}
	return out, nil
}

// exitNotShown is handmerge's exit when the commits are not only merges of main, or what was settled by hand in them cannot all be shown.
const exitNotShown = 14

// HandMerge says whether every commit of head that whoever saw seen has not seen is a merge of main, and if so what those merges settled by hand ("" for none). merged false: not that,
// or not all of it can be shown.
func (s *Store) HandMerge(ctx context.Context, project, head, seen string) (hand string, merged bool, err error) {
	repo, ok := s.Repo(project)
	if !ok || !commitRe.MatchString(head) || !commitRe.MatchString(seen) {
		return "", false, nil
	}
	out, rc, err := s.runRaw(ctx, nil, "", "handmerge", repo, head, seen)
	if rc == exitNotShown {
		return "", false, nil
	}
	if err != nil || !utf8.ValidString(out) || strings.ContainsRune(out, 0) {
		return "", false, err
	}
	return out, true, nil
}

// Package skills is the product's side of the skills store (design 9.3, backlog M4.2). The store is git: a bare repository skills.git, a read-only export of main's head per commit that runs mount at
// /skills, and a clone on a branch for an agent with skill_write. The git commands live in ops/skills/skills.sh (the one place the product runs git, never in a tree an agent wrote); this package
// calls it, reads the description of a skill from its SKILL.md, and names what a run is given.
package skills

import (
	"agent_orchestrator/pkg/cut"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"agent_orchestrator/pkg/boximages"
)

// FromEnv is the skills store of this instance: AO_SKILLS_DIR holds skills.git and export/, AO_SKILLS_SCRIPT is ops/skills/skills.sh as deployed, AO_GIT_IMAGE the take-back image.
// nil when AO_SKILLS_DIR is not set: then no skills are mounted and the Skills page says so.
func FromEnv() *Store {
	dir := os.Getenv("AO_SKILLS_DIR")
	if dir == "" {
		return nil
	}
	return &Store{Script: envOr("AO_SKILLS_SCRIPT", "/srv/ao_app/bin/skills.sh"), Repo: filepath.Join(dir, "skills.git"), Export: filepath.Join(dir, "export"), Image: envOr("AO_GIT_IMAGE", "localhost/ao-tools-build:1")}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// Store is where skills live on this box.
type Store struct {
	Script string // ops/skills/skills.sh as installed
	Repo   string // the bare repository, <dir>/skills.git
	Export string // <dir>/export: one directory per commit
	Image  string // the container image with git that reads an agent's clone back (takeback)
}

func (s *Store) run(ctx context.Context, args ...string) (string, error) {
	return s.runEnv(ctx, 60*time.Second, nil, args...)
}

// runEnv is run with a bound and extra environment (the token of one mirror fetch), which is taken out of any error text.
func (s *Store) runEnv(ctx context.Context, bound time.Duration, env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Script, args...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // as in pkg/gitsync: a timeout takes the script's children with it
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 9 && (args[0] == "clone" || args[0] == "takeback") { // the script's "image not on this box"
			return "", &boximages.MissingError{Ref: s.Image, Why: "the skills take-back needs it"}
		}
		return "", fmt.Errorf("skills %s: %v: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// Seed puts the skills of the source directories on main (when they differ) and returns main's head.
func (s *Store) Seed(ctx context.Context, sources ...string) (string, error) {
	return s.run(ctx, append([]string{"seed", s.Repo}, sources...)...)
}

// Head is the commit main is at; Mount makes (once per commit) the read-only export of it and returns its directory and the commit.
func (s *Store) Head(ctx context.Context) (string, error) { return s.run(ctx, "head", s.Repo) }

func (s *Store) Mount(ctx context.Context) (dir, commit string, err error) {
	if commit, err = s.Head(ctx); err != nil {
		return "", "", err
	}
	dir, err = s.run(ctx, "export", s.Repo, s.Export)
	return dir, commit, err
}

// SourceNameRe is a skill source's name (migration 0729's CHECK): it names its mirror and export directories, so it is held here too.
var SourceNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

var commitRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// MirrorRepo is the bare mirror of the git skill source name: <dir>/sources/<name>.git, beside skills.git (design M3 §6.2).
func (s *Store) MirrorRepo(name string) string {
	return filepath.Join(filepath.Dir(s.Repo), "sources", name+".git")
}

// MirrorExport is the directory of the source's exports, one per commit: <dir>/export/<name>/ (the local source's are <dir>/export/<commit>/, as runs mount them today; a
// commit id is never a source name).
func (s *Store) MirrorExport(name string) string { return filepath.Join(s.Export, name) }

// ExportDir is where the export of a source's commit is under the exports root (<dir>/export): the local source's at <root>/<commit>, a git source's at <root>/<name>/<commit>.
// ExportAt makes it; the run page reads it through this one rule.
func ExportDir(root, source, commit string) string {
	if source == "local" {
		return filepath.Join(root, commit)
	}
	return filepath.Join(root, source, commit)
}

// MirrorBound is how long one fetch of a skill source may take.
const MirrorBound = 3 * time.Minute

// Mirror fetches the git skill source name from url (cloned the first time, fetched after) and returns the commit the branch ref is at. token "" is a public repository; a
// token reaches git only as this call's header (ops/skills/skills.sh mirror) and is taken out of any error.
func (s *Store) Mirror(ctx context.Context, name, url, ref, token string) (string, error) {
	if !SourceNameRe.MatchString(name) {
		return "", fmt.Errorf("%q is not a skill source name", name)
	}
	var env []string
	if token != "" {
		env = []string{"SKILLS_GIT_TOKEN=" + token}
	}
	out, err := s.runEnv(ctx, MirrorBound, env, "mirror", s.MirrorRepo(name), url, ref)
	if err != nil && token != "" {
		err = fmt.Errorf("%s", strings.ReplaceAll(err.Error(), token, "[token]"))
	}
	if err == nil && !commitRe.MatchString(out) {
		err = fmt.Errorf("skills mirror: %q is not a commit id", out)
	}
	return out, err
}

// Probe is the read-only check of the git skill source at url (git ls-remote of its branch ref; ops/skills/skills.sh probe): the commit the branch is at, with nothing fetched or
// written. A token reaches git only as this call's header and is taken out of any error.
func (s *Store) Probe(ctx context.Context, url, ref, token string) (string, error) {
	var env []string
	if token != "" {
		env = []string{"SKILLS_GIT_TOKEN=" + token}
	}
	out, err := s.runEnv(ctx, probeBound, env, "probe", url, ref)
	if err != nil && token != "" {
		err = fmt.Errorf("%s", strings.ReplaceAll(err.Error(), token, "[token]"))
	}
	if err == nil && !commitRe.MatchString(out) {
		err = fmt.Errorf("skills probe: %q is not a commit id", out)
	}
	return out, err
}

// probeBound is how long one probe of a skill source may take.
const probeBound = 30 * time.Second

// ExportAt makes (once per commit) the read-only export of the source's commit and returns its directory: the local source's at <dir>/export/<commit>/ (the one runs mount),
// a git source's at <dir>/export/<name>/<commit>/.
func (s *Store) ExportAt(ctx context.Context, name, commit string) (string, error) {
	if !commitRe.MatchString(commit) {
		return "", fmt.Errorf("%q is not a commit id", commit)
	}
	if name == "local" {
		return s.run(ctx, "export", s.Repo, s.Export, commit)
	}
	if !SourceNameRe.MatchString(name) {
		return "", fmt.Errorf("%q is not a skill source name", name)
	}
	return s.run(ctx, "export", s.MirrorRepo(name), s.MirrorExport(name), commit)
}

// DropMirror deletes the git source's mirror and its exports (after its row is removed). The local source is never dropped.
func (s *Store) DropMirror(name string) error {
	if name == "local" || !SourceNameRe.MatchString(name) {
		return fmt.Errorf("%q is not a git skill source", name)
	}
	if err := os.RemoveAll(s.MirrorRepo(name)); err != nil {
		return err
	}
	return os.RemoveAll(s.MirrorExport(name))
}

// A skill source's export holds what a remote repository put there, so the app reads it as plain files only: a skill whose folder or SKILL.md is a symbolic link (which
// could point at a file of this box) is not a skill of the listing, and is never read.

// plainSkill opens a skill's SKILL.md when neither its folder nor the file is a symbolic link.
func plainSkill(exportDir, name string) (*os.File, error) {
	if !nameRe.MatchString(name) {
		return nil, fmt.Errorf("%q is not a skill name", name)
	}
	d, err := os.Lstat(filepath.Join(exportDir, name))
	if err != nil || !d.IsDir() {
		return nil, fmt.Errorf("the skill %q is not in this export", name)
	}
	p := filepath.Join(exportDir, name, "SKILL.md")
	if f, err := os.Lstat(p); err != nil || !f.Mode().IsRegular() {
		return nil, fmt.Errorf("the skill %q is not in this export (its SKILL.md is missing or not a plain file)", name)
	}
	return os.Open(p)
}

// ListPlain names the skills of an export (each folder that holds a SKILL.md), sorted, leaving out a skill that is a symbolic link.
func ListPlain(exportDir string) []string {
	es, _ := os.ReadDir(exportDir)
	var out []string
	for _, e := range es {
		if f, err := plainSkill(exportDir, e.Name()); err == nil {
			f.Close()
			out = append(out, e.Name())
		}
	}
	return out
}

// DescribePlain is the one line that says what a skill of a source's export is for (Describe's rule, for a plain file only).
func DescribePlain(exportDir, name string) (string, error) {
	f, err := plainSkill(exportDir, name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return description(f), nil
}

// ReadPlain is a skill's SKILL.md in a source's export, plain files only, bounded to 256 KiB (a page shows it).
func ReadPlain(exportDir, name string) (string, error) {
	f, err := plainSkill(exportDir, name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b := make([]byte, 256<<10)
	n, _ := io.ReadFull(f, b)
	return string(b[:n]), nil
}

// Clone makes (or reuses) the clone a run with skill_write is given, on its own branch.
func (s *Store) Clone(ctx context.Context, dir, branch string) error {
	_, err := s.run(ctx, "clone", s.Repo, dir, branch, s.Image)
	return err
}

// Takeback reads the branch the agent committed in dir back into the repository, by a bundle made in a container; it returns the branch name (always skill/...).
func (s *Store) Takeback(ctx context.Context, dir string) (string, error) {
	return s.run(ctx, "takeback", s.Repo, dir, s.Image)
}

// Restore gives a box without skills the ones an export names (R23): the repository at url cloned with main at commit (ops/skills/skills.sh restore). Refused in words when this box
// holds other skills already, when url cannot be cloned, or when it lacks the commit.
func (s *Store) Restore(ctx context.Context, url, commit string) error {
	_, err := s.run(ctx, "restore", s.Repo, url, commit)
	return err
}

// RestoreRef gives this box the skills an export names (skills.json, R23; `ao config import` and the Settings page's import): a repository address is cloned at the commit into
// st (Restore); a directory of the box the export came from, or a box with no skills directory (st nil), is said in words and changes nothing. So is a clone that fails (e.g. a
// private repository and no credential on this box, an origin without the commit, or a box that holds skills already): the config is imported already, and the words say what
// to do; the restore of everything else goes on (R42 D).
func RestoreRef(ctx context.Context, st *Store, ref []byte) (string, error) {
	var r struct{ Repo, Commit string }
	if err := json.Unmarshal(ref, &r); err != nil {
		return "", fmt.Errorf("skills.json: %v", err)
	}
	switch {
	case filepath.IsAbs(r.Repo):
		return fmt.Sprintf("skills were not restored: skills.json names %s, a directory of the box it was exported from (set skills_repo to the skills repository's address there and export again)", r.Repo), nil
	case st == nil:
		return "skills were not restored: this box has no skills directory (AO_SKILLS_DIR)", nil
	}
	if err := st.Restore(ctx, r.Repo, r.Commit); err != nil {
		return fmt.Sprintf("skills were NOT restored from %s at %s: %v. The rest of the config is imported; once that is mended, importing this export again restores them", r.Repo, r.Commit, err), nil
	}
	return fmt.Sprintf("skills restored: %s at %s", r.Repo, r.Commit), nil
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// Describe returns the path of a skill's SKILL.md as the run sees it (/skills/<name>/SKILL.md) and the one line that says what it is for, read from the `description:` of its front matter in
// the export of dir. A skill the export does not hold is an error in words (readiness refuses a run that is told about a skill it was not given).
func Describe(exportDir, name string) (path, desc string, err error) {
	if !nameRe.MatchString(name) {
		return "", "", fmt.Errorf("%q is not a skill name", name)
	}
	f, err := os.Open(filepath.Join(exportDir, name, "SKILL.md"))
	if err != nil {
		return "", "", fmt.Errorf("the skill %q is not in the skills repository's main", name)
	}
	defer f.Close()
	return "/skills/" + name + "/SKILL.md", description(f), nil
}

// description is the one line of a SKILL.md's front matter `description:`.
func description(f io.Reader) string { return oneLine(frontField(f, "description"), 220) }

// frontField is the value of key in a SKILL.md's front matter (the lines between the first two "---"), unquoted; "" when the front matter does not set it.
func frontField(f io.Reader, key string) (v string) {
	sc := bufio.NewScanner(f)
	in := false
	for sc.Scan() {
		l := sc.Text()
		if strings.TrimSpace(l) == "---" {
			if in {
				break
			}
			in = true
			continue
		}
		if in && strings.HasPrefix(l, key+":") {
			v = strings.Trim(strings.TrimSpace(strings.TrimPrefix(l, key+":")), `"'`)
		}
	}
	return v
}

// HiddenPlain says whether a skill of a source's export (plain files only) says `user-invocable: false` in its front matter. Claude leaves such a skill out of the skills
// its init event lists (it is still loaded), so what the run received is compared without it (environment.Received.Unlisted).
func HiddenPlain(exportDir, name string) bool {
	f, err := plainSkill(exportDir, name)
	if err != nil {
		return false
	}
	defer f.Close()
	return strings.EqualFold(frontField(f, "user-invocable"), "false")
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = cut.At(s, n) + "..."
	}
	return s
}

// Save writes one skill's SKILL.md as a new commit on main, made by who (the person who saved it), and returns the commit. The next run mounts it; a run that is going keeps its commit.
func (s *Store) Save(ctx context.Context, name, text, who string) (string, error) {
	if !nameRe.MatchString(name) {
		return "", fmt.Errorf("%q is not a skill name", name)
	}
	f, err := os.CreateTemp("", "skill-*.md")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(text)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	return s.run(ctx, "save", s.Repo, name, f.Name(), who)
}

// Version is one commit of main that changed a skill's SKILL.md.
type Version struct {
	Commit, Who, Subject string
	At                   time.Time
}

// Versions lists the commits of main that changed the skill's SKILL.md, newest first.
func (s *Store) Versions(ctx context.Context, name string) ([]Version, error) {
	if !nameRe.MatchString(name) {
		return nil, fmt.Errorf("%q is not a skill name", name)
	}
	out, err := s.run(ctx, "log", s.Repo, name)
	if err != nil {
		return nil, err
	}
	var vs []Version
	for _, l := range strings.Split(out, "\n") {
		p := strings.SplitN(l, "\t", 4)
		if len(p) != 4 {
			continue
		}
		sec, _ := strconv.ParseInt(p[2], 10, 64)
		vs = append(vs, Version{Commit: p[0], Who: p[1], At: time.Unix(sec, 0), Subject: p[3]})
	}
	return vs, nil
}

// List names the skills of an export directory (each directory that holds a SKILL.md), sorted.
func List(exportDir string) []string {
	es, _ := os.ReadDir(exportDir)
	var out []string
	for _, e := range es {
		if e.IsDir() && nameRe.MatchString(e.Name()) {
			if _, err := os.Stat(filepath.Join(exportDir, e.Name(), "SKILL.md")); err == nil {
				out = append(out, e.Name())
			}
		}
	}
	return out
}

// Text is a local skill's SKILL.md on main's head; false when main does not hold the skill.
func (s *Store) Text(ctx context.Context, name string) (string, bool, error) {
	dir, _, err := s.Mount(ctx)
	if err != nil {
		return "", false, err
	}
	if _, _, err := Describe(dir, name); err != nil {
		return "", false, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, name, "SKILL.md"))
	return string(b), err == nil, err
}

// VersionCount is how many commits of main changed the skill's SKILL.md.
func (s *Store) VersionCount(ctx context.Context, name string) (int, error) {
	vs, err := s.Versions(ctx, name)
	return len(vs), err
}

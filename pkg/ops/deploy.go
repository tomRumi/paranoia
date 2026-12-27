package ops

// Update Paranoia (Settings, /settings/deploy): the app deploys nothing and holds no root. A request is one line in a file (the time and who asked) that a root path unit on the box
// watches; the box runs the deploy, with its own backup, health check and restore, and writes a status file. This is the one place that writes the request and reads the status: the
// owner's page and the deputy-owner's gateway both call it.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
)

// DeployRequestPath is the file the box watches (AO_DEPLOY_REQUEST); its directory exists only where updating from the page is set up.
func DeployRequestPath() string {
	if p := os.Getenv("AO_DEPLOY_REQUEST"); p != "" {
		return p
	}
	return filepath.Join(os.Getenv("HOME"), "run", "deploy", "request")
}

// DeployStatusPath is the file the deploy writes its outcome to (AO_DEPLOY_STATUS).
func DeployStatusPath() string {
	if p := os.Getenv("AO_DEPLOY_STATUS"); p != "" {
		return p
	}
	return "/var/lib/paranoia/deploy/status.json"
}

// DeployStatus is the status file: State is running, deployed, nothing (main runs already), waiting (queued: runs live or another deploy holds it back; the box starts it again by itself), failed or stuck.
type DeployStatus struct {
	State, Text, At, Rev, Version string
	When                          time.Time
}

// Deploy is the request and the status of an update; DB is where the request's history row goes. Version and Revision are what runs (RELEASE_VERSION and the commit), against which a
// release on GitHub is compared.
type Deploy struct {
	DB                *pgxpool.Pool
	Version, Revision string
}

// SetUp is whether this instance can update from the page: the box marks it with the file "updates" in the request directory (ops/deploy.sh): empty where main's read credential is
// stored, else holding the GitHub repository the release came from (Source).
func (Deploy) SetUp() bool {
	_, err := os.Stat(filepath.Join(filepath.Dir(DeployRequestPath()), "updates"))
	return err == nil
}

// CanAsk is whether the box takes the page's requests at all: the request directory exists where root's path unit listens (ops/deploy.sh). Connect harness-memory needs only this.
func (Deploy) CanAsk() bool {
	st, err := os.Stat(filepath.Dir(DeployRequestPath()))
	return err == nil && st.IsDir()
}

// MemoryConnected is whether this install has a memory service: its address is in the app's environment (AO_MEMORY_URL, written by ops/instance.sh only when AO_MEMORY=yes).
func MemoryConnected() bool { return os.Getenv("AO_MEMORY_URL") != "" }

// RequestKind is the kind of the request on the box's desk: "memory" for Connect harness-memory, "" for an update (the line's third word; ops/autodeploy.sh reads the same).
func (Deploy) RequestKind() string {
	b, err := os.ReadFile(DeployRequestPath())
	if err != nil {
		return ""
	}
	if f := strings.Fields(string(b)); len(f) >= 3 {
		return f[2]
	}
	return ""
}

// Status is the last outcome the box wrote; false when there is none.
func (Deploy) Status() (DeployStatus, bool) {
	var st DeployStatus
	b, err := os.ReadFile(DeployStatusPath())
	if err != nil || json.Unmarshal(b, &st) != nil || st.State == "" {
		return DeployStatus{}, false
	}
	st.When, _ = time.Parse(time.RFC3339, st.At)
	return st, true
}

// Waiting is when a request is on the box's desk that its status does not answer yet (the status file is older than the request, or there is none); "" when none is.
func (Deploy) Waiting(st DeployStatus, seen bool) string {
	if fi, err := os.Stat(DeployRequestPath()); err == nil && (!seen || fi.ModTime().Truncate(time.Second).After(st.When)) {
		return fi.ModTime().UTC().Format("2006-01-02 15:04 UTC")
	}
	return ""
}

// Request writes the request file (a temporary file in its directory, then a rename, so the box never sees half of it) and the history row, as `by`; who is the login or agent named in the
// request line. An install from GitHub names the release it asks for (tag and commit, as Newest gave them), and only the newest, newer one is taken; an install from Forgejo names none.
// Where updating is not set up it refuses in words and writes nothing.
func (d Deploy) Request(ctx context.Context, by int64, who, tag, commit string) error {
	if !d.SetUp() {
		return contract.Refuse(404, "Nothing was requested: updating from this page is not set up on this instance.")
	}
	if d.Source() == "" {
		if tag != "" || commit != "" {
			return contract.Refuse(409, "Nothing was requested: this install deploys the protected main of Forgejo; no release is named.")
		}
		return d.ask(ctx, by, who, "", "deploy.requested", "asked the box to deploy the protected main")
	}
	r := d.Newest(ctx)
	switch {
	case r.Problem != "":
		return contract.Refuse(502, "Nothing was requested: %s.", r.Problem)
	case !r.Newer:
		return contract.Refuse(409, "Nothing was requested: %s is the newest release, and %s runs.", r.Tag, d.Version)
	case tag != r.Tag || commit != r.Commit:
		return contract.Refuse(409, "Nothing was requested: the newest release is now %s (commit %s). Name that one, after looking at it.", r.Tag, r.Commit)
	}
	return d.ask(ctx, by, who, "release "+tag+" "+commit, "deploy.requested", fmt.Sprintf("asked the box to install release %s (commit %s) from GitHub", tag, commit[:7]))
}

// RequestMemory asks the box to connect the memory service harness-memory (hms): root installs it from the running release and deploys that release again with memory on
// (ops/memory/attach.sh, run by ops/autodeploy.sh for this kind). Refused in words where memory is connected already or the box takes no requests from the page.
func (d Deploy) RequestMemory(ctx context.Context, by int64, who string) error {
	if MemoryConnected() {
		return contract.Refuse(409, "Nothing was requested: the memory service is already connected.")
	}
	if !d.CanAsk() {
		return contract.Refuse(404, "Nothing was requested: this instance takes no requests from the page. As root, run ops/memory/attach.sh of the running release, or install with --memory yes.")
	}
	return d.ask(ctx, by, who, "memory", "memory.connect.requested", "asked the box to connect the memory service (harness-memory)")
}

// ask writes the request line "<time> <who>[ <kind>]" (a temporary file, then a rename: the box never sees half of it) and its history row.
func (d Deploy) ask(ctx context.Context, by int64, who, kind, action, summary string) error {
	path := DeployRequestPath()
	tmp := path + ".tmp"
	line := strings.TrimSpace(fmt.Sprintf("%s %s %s", time.Now().UTC().Format(time.RFC3339), who, kind)) + "\n"
	err := os.WriteFile(tmp, []byte(line), 0o644)
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("Nothing was requested: %w", err)
	}
	_, err = d.DB.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary) VALUES ($1,'config',$2,$3)`, by, action, summary)
	return err
}

// StatusWords is the last outcome and any request waiting, in one sentence, for the deputy-owner's answer. On an install from GitHub it names the newest release by tag and commit,
// never by its text, which is anyone's to write who publishes there.
func (d Deploy) StatusWords(ctx context.Context) (string, error) {
	st, seen := d.Status()
	words := "No update has run yet."
	if seen {
		words = fmt.Sprintf("The last update: %s at %s (%s, version %s). %s", st.State, st.At, st.Rev, st.Version, st.Text)
	}
	if w := d.Waiting(st, seen); w != "" {
		words += " A request from " + w + " waits for the box."
	}
	if !d.SetUp() {
		words += " Updating from the app is not set up on this instance."
	}
	if repo := d.Source(); repo != "" {
		switch r := d.Newest(ctx); {
		case r.Problem != "":
			words += fmt.Sprintf(" This install updates from GitHub (%s), which could not be looked at: %s.", repo, r.Problem)
		case r.Newer:
			words += fmt.Sprintf(" This install updates from GitHub (%s). Running %s; the newer release is %s, commit %s: to install it, request a deploy naming that release and commit.", repo, d.Version, r.Tag, r.Commit)
		default:
			words += fmt.Sprintf(" This install updates from GitHub (%s). Running %s is the newest (the newest release is %s).", repo, d.Version, r.Tag)
		}
	}
	return words, nil
}

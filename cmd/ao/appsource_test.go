package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/store/dbtest"
	"github.com/jackc/pgx/v5/pgxpool"
)

// lookScript stands for gitsync.sh in the commands a run with no card uses; its code host fails or, with a file "<script>.silent", never answers. pkg/gitsync view_test.go runs the real one.
const lookScript = `#!/bin/sh
echo "$@" >> "$0.calls"
case $1 in
pull) [ -e "$0.silent" ] && exec sleep 60; echo "the code host is down" >&2; exit 1 ;;
tip) git --git-dir="$2" log -1 --format=%ct refs/heads/main 2>/dev/null || : ;;
snapshot) [ -d "$3/.git" ] || git clone -q "$2" "$3" >/dev/null 2>&1
  git -C "$3" fetch -q "$2" main && git -C "$3" checkout -qf --detach FETCH_HEAD && git -C "$3" rev-parse HEAD ;;
esac
`

func gitDo(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// addCommit puts a commit on main of the bare repository and returns it.
func addCommit(t *testing.T, repo string) string {
	t.Helper()
	tree := gitDo(t, "--git-dir="+repo, "hash-object", "-w", "-t", "tree", "/dev/null")
	args := []string{"--git-dir=" + repo, "commit-tree", tree, "-m", strconv.FormatInt(time.Now().UnixNano(), 10)}
	if p, err := exec.Command("git", "--git-dir="+repo, "rev-parse", "-q", "--verify", "main").Output(); err == nil {
		args = append(args, "-p", strings.TrimSpace(string(p)))
	}
	c := gitDo(t, args...)
	gitDo(t, "--git-dir="+repo, "update-ref", "refs/heads/main", c)
	return c
}

type lookFix struct {
	t    *testing.T
	ctx  context.Context
	pool *pgxpool.Pool
	l    *looker
	head string // main of the project demo
	repo string
	no   int
}

func lookSetup(t *testing.T) *lookFix {
	t.Helper()
	ctx, pool := seeded(t, "rw", 910)
	dir := t.TempDir()
	script := filepath.Join(dir, "gitsync.sh")
	os.WriteFile(script, []byte(lookScript), 0o755)
	repo := filepath.Join(dir, "repos", "demo.git")
	gitDo(t, "init", "-q", "--bare", "-b", "main", repo)
	rev := strings.Repeat("c", 40)
	os.MkdirAll(filepath.Join(dir, "releases", rev), 0o755)
	os.WriteFile(filepath.Join(dir, "releases", rev, "REVISION"), []byte(rev+"\n"), 0o644)
	gs := &gitsync.Store{Script: script, Dir: filepath.Join(dir, "repos"), Image: "img"}
	return &lookFix{t: t, ctx: ctx, pool: pool, head: addCommit(t, repo), repo: repo, no: 920,
		l: &looker{pool: pool, gs: gs, life: ctx, releases: filepath.Join(dir, "releases"), revision: rev, wait: time.Second}}
}

func (f *lookFix) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.ctx, q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

// chatOf is a chat of the agent about project, or one that starts runs for runs ("" none).
func (f *lookFix) chatOf(agent, project, runs string) (id int64) {
	f.t.Helper()
	if err := f.pool.QueryRow(f.ctx, `INSERT INTO ao.chats(agent_id, created_by, project_id, runs_project_id) SELECT a.id, a.id, (SELECT id FROM ao.projects WHERE slug=$2), (SELECT id FROM ao.projects WHERE slug=$3)
		FROM ao.agents a WHERE a.name=$1 RETURNING id`, agent, project, runs).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// run is a run of the agent: a turn of chat, or with chat 0 a run of a card of demo (card false: no card either, as a done check).
func (f *lookFix) run(key, agent string, chat int64, card bool) contract.WakeSpec {
	f.t.Helper()
	f.no++
	if _, _, err := dbtest.InsertRun(f.ctx, f.pool, key, "rw", "", f.no); err != nil {
		f.t.Fatal(err)
	}
	f.exec(`UPDATE ao.runs r SET agent_id=a.id, agent_version_id=a.current_version_id FROM ao.agents a WHERE a.name=$2 AND r.run_key=$1`, key, agent)
	sp := contract.WakeSpec{RunKey: key, Mode: "rw", Agent: agent, CardUID: "chat-1"}
	switch {
	case card:
		sp.Project, sp.CardKey = "demo", "DEMO-"+strconv.Itoa(f.no)
	case chat != 0:
		f.exec(`UPDATE ao.runs SET kind='chat', card_id=NULL, project_id=NULL, node_id=NULL, stage_key=NULL, workflow_version_id=NULL, chat_id=$2 WHERE run_key=$1`, key, chat)
	default:
		f.exec(`UPDATE ao.runs SET kind='check' WHERE run_key=$1`, key)
		f.exec(`INSERT INTO ao.deputy_checks(card_id, placement, attempt, started_by, run_id) SELECT card_id, 1, 1, agent_id, id FROM ao.runs WHERE run_key=$1`, key)
		f.exec(`UPDATE ao.runs SET card_id=NULL, project_id=NULL, node_id=NULL, stage_key=NULL, workflow_version_id=NULL WHERE run_key=$1`, key)
	}
	return sp
}

func (f *lookFix) look(sp contract.WakeSpec, ws string) (*contract.Look, string) {
	f.t.Helper()
	look, notice, err := f.l.look(f.ctx, sp, ws)
	if err != nil {
		f.t.Fatal(err)
	}
	return look, notice
}

// PAR-221: every run with no card reads the code of the one project it is about, the deputy-owner also Paranoia's own source, and a card's run keeps its own clone.
func TestARunWithNoCardReadsItsProjectAndTheDeputyParanoiaToo(t *testing.T) {
	f := lookSetup(t)
	for _, c := range []struct {
		name      string
		sp        contract.WakeSpec
		paranoia  bool
		ofProject bool
	}{
		{"an architect's chat about a project", f.run("k-a", "architect", f.chatOf("architect", "demo", ""), false), false, true},
		{"the deputy-owner's chat that starts runs for one", f.run("k-d", "deputy-owner", f.chatOf("deputy-owner", "", "demo"), false), true, true},
		{"a done check", f.run("k-c", "deputy-owner", 0, false), true, true},
		{"the deputy-owner's chat about no project", f.run("k-n", "deputy-owner", f.chatOf("deputy-owner", "", ""), false), true, false},
		{"an architect's chat about no project", f.run("k-an", "architect", f.chatOf("architect", "", ""), false), false, false},
	} {
		ws := t.TempDir()
		look, notice := f.look(c.sp, ws)
		if notice != "" || (look.Paranoia != "") != c.paranoia {
			t.Errorf("%s: notice %q, /paranoia %q", c.name, notice, look.Paranoia)
		}
		if c.ofProject && (look.Project != "demo" || look.Work != filepath.Join(ws, "code", "demo") || gitDo(t, "-C", look.Work, "rev-parse", "HEAD") != f.head || !strings.Contains(look.Words, f.head[:12])) {
			t.Errorf("%s: %+v, want demo at %s", c.name, look, f.head)
		}
		if !c.ofProject {
			if e, err := os.ReadDir(look.Work); look.Project != "" || err != nil || len(e) != 0 || !strings.Contains(look.Words, "about no project") {
				t.Errorf("%s: /work must be empty and say why: %+v %v", c.name, look, err)
			}
		}
	}
	if look, notice := f.look(f.run("k-card", "deputy-owner", 0, true), t.TempDir()); look == nil || look.Paranoia == "" || look.Work != "" || notice != "" {
		t.Errorf("the deputy-owner's run on a card: %+v %q", look, notice)
	}
	if look, _ := f.look(f.run("k-eng", "engineer", 0, true), t.TempDir()); look != nil {
		t.Errorf("a card's run of another agent: %+v", look)
	}
	f.l.revision = strings.Repeat("d", 40) // no release folder of this version
	look, notice := f.look(f.run("k-x", "deputy-owner", f.chatOf("deputy-owner", "demo", ""), false), t.TempDir())
	if look.Paranoia != "" || !strings.HasPrefix(notice, chat.SourceLine) || !strings.Contains(notice, "/paranoia") || !strings.Contains(notice, f.l.revision[:12]) {
		t.Errorf("without a release folder: %+v %q", look, notice)
	}
}

// Between two turns of one workspace the code moves on: the second turn sees the new commit and is told it changed.
func TestTheNextTurnSeesTheNewCommitAndSaysSo(t *testing.T) {
	f := lookSetup(t)
	c, ws := f.chatOf("architect", "demo", ""), t.TempDir()
	if look, _ := f.look(f.run("k-1", "architect", c, false), ws); look.Changed {
		t.Fatal("the first turn has nothing to have changed from")
	}
	if look, _ := f.look(f.run("k-2", "architect", c, false), ws); look.Changed {
		t.Fatal("the same commit is no change")
	}
	head := addCommit(t, f.repo)
	sp := f.run("k-3", "architect", c, false)
	for range 2 { // a run prepared again answers the same
		if look, _ := f.look(sp, ws); !look.Changed || gitDo(t, "-C", look.Work, "rev-parse", "HEAD") != head {
			t.Fatalf("%+v, want changed to %s", look, head)
		}
	}
}

// Code and the open web never meet: an agent with open web, the deputy-owner aside, gets no project code, and the thread says so once; a run with code is never let out, whatever the switches say.
func TestCodeAndTheOpenWebNeverMeet(t *testing.T) {
	f := lookSetup(t)
	f.exec(`UPDATE ao.agent_versions SET open_web=true, no_tool_servers=true`)
	c, ws := f.chatOf("architect", "demo", ""), t.TempDir()
	sp := f.run("k-w1", "architect", c, false)
	look, notice := f.look(sp, ws)
	if look.Project != "" || !strings.Contains(look.Words, "open web") || !strings.HasPrefix(notice, chat.SourceLine) {
		t.Fatalf("%+v %q", look, notice)
	}
	f.exec(`INSERT INTO ao.messages(chat_id, role, body, run_id, created_by) SELECT $1, 'system', $2, id, agent_id FROM ao.runs WHERE run_key='k-w1'`, c, notice)
	if _, again := f.look(sp, ws); again != notice {
		t.Errorf("the same run prepared again: %q", again)
	}
	if look, again := f.look(f.run("k-w2", "architect", c, false), ws); again != "" || !strings.Contains(look.Words, "open web") {
		t.Errorf("the second turn: the thread was told already, the run is told every time: %q %q", again, look.Words)
	}

	// a woken deputy run with the code of a project: every switch of open web is on, and it stays in
	woken := f.run("k-wk", "deputy-owner", 0, false)
	f.exec(`UPDATE ao.runs SET mode='ro', attended=false, grant_json='{}' WHERE run_key='k-wk'`)
	woken.Look, _ = f.look(woken, t.TempDir())
	if woken.Look.Project != "demo" {
		t.Fatalf("the deputy-owner keeps the code with open web: %+v", woken.Look)
	}
	if open, err := openEgress(f.ctx, f.pool, woken); open || err != nil {
		t.Fatalf("a run with code was let out: %v %v", open, err)
	}
	woken.Look = nil
	if open, err := openEgress(f.ctx, f.pool, woken); !open || err != nil {
		t.Fatalf("without code the switches would have let it out, so the test proves nothing: %v %v", open, err)
	}
	// a typed turn about a project keeps the hold open web puts on its writes
	typed := f.run("k-ty", "deputy-owner", f.chatOf("deputy-owner", "demo", ""), false)
	f.exec(`UPDATE ao.runs SET attended=true, grant_json='{}' WHERE run_key='k-ty'`)
	typed.Look, _ = f.look(typed, t.TempDir())
	open, err := openEgress(f.ctx, f.pool, typed)
	var out, held bool
	if err2 := f.pool.QueryRow(f.ctx, `SELECT open_egress, writes_held FROM ao.runs WHERE run_key='k-ty'`).Scan(&out, &held); err2 != nil {
		t.Fatal(err2)
	}
	if open || err != nil || out || !held {
		t.Fatalf("open %v %v, open_egress %v, writes_held %v", open, err, out, held)
	}
}

// The Work step is a card's alone: a run with no card is prepared on no branch.
func TestTheWorkStepIsForACardsRunOnly(t *testing.T) {
	f := lookSetup(t)
	work := workOf(f.l.gs)
	if _, _, err := work(f.ctx, contract.WakeSpec{CardUID: "chat-1", Agent: "deputy-owner"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f.l.gs.Script + ".calls"); len(b) != 0 {
		t.Fatalf("a card-less run asked the script for %s", b)
	}
	if _, _, err := work(f.ctx, contract.WakeSpec{Project: "demo", CardKey: "DEMO-1", CardUID: "u"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f.l.gs.Script + ".calls"); !strings.Contains(string(b), "prepare "+f.repo) {
		t.Fatalf("a card's run is prepared on its branch: %s", b)
	}
}

// prepare takes the run through the walled launcher's own Prepare, podman a script that says yes, and answers the prepared wake and the container's arguments.
func (f *lookFix) prepare(sp contract.WakeSpec) (contract.WakeSpec, []string) {
	f.t.Helper()
	d := f.t.TempDir()
	stub := filepath.Join(d, "podman")
	os.WriteFile(stub, []byte("#!/bin/sh\ncase \"$1 $2\" in 'network inspect') echo 10.91.100.0/24;; esac\n"), 0o755)
	os.MkdirAll(filepath.Join(d, "lists"), 0o755)
	w := &launcher.Walls{Step: launcher.Step{Podman: stub, RunDir: filepath.Join(d, "runs"), Instance: "t"},
		Net: launcher.NetConfig{Base: "10.91", First: 100, Last: 200, Squid: "squid", ListsDir: filepath.Join(d, "lists")}, Look: f.l.look, Work: workOf(f.l.gs)}
	sp.Name, sp.Instance, sp.Verb, sp.Harness, sp.Message = "ao-"+sp.RunKey, "t", "start", "/h/fake", "go"
	sp.Image = "localhost/img@sha256:" + strings.Repeat("a", 64)
	sp, err := w.Prepare(f.ctx, sp)
	if err != nil {
		f.t.Fatalf("%s did not start: %v", sp.RunKey, err)
	}
	a, err := launcher.PodmanArgs([]string{"run", "-d"}, w.RunSpec(sp))
	if err != nil {
		f.t.Fatal(err)
	}
	return sp, a
}

// mounted is the host folder and mode the arguments mount at place, "" when nothing is mounted there.
func mounted(args []string, place string) string {
	for _, a := range args {
		if from, rest, ok := strings.Cut(a, ":"+place+":"); ok {
			return from + " " + rest
		}
	}
	return ""
}

// Every kind of run of the deputy-owner mounts the folder of the commit that runs, read-only, on a box with no repository; another running commit, another folder.
func TestEveryKindOfRunOfTheDeputyMountsTheRunningCommit(t *testing.T) {
	f := lookSetup(t)
	f.l.gs.Dir = t.TempDir()
	var sched int64
	if err := f.pool.QueryRow(f.ctx, `INSERT INTO ao.schedules(name, prompt, spec, next_run_at, created_by) SELECT 'Daily','Check.','daily at 06:00', now(), id FROM ao.agents WHERE name='deputy-owner' RETURNING id`).Scan(&sched); err != nil {
		t.Fatal(err)
	}
	for _, letter := range []string{"c", "e"} {
		rev := strings.Repeat(letter, 40)
		f.l.revision = rev
		os.MkdirAll(filepath.Join(f.l.releases, rev), 0o755)
		os.WriteFile(filepath.Join(f.l.releases, rev, "REVISION"), []byte(rev+"\n"), 0o644)
		scheduled := f.chatOf("deputy-owner", "", "")
		f.exec(`UPDATE ao.chats SET schedule_id=$2 WHERE id=$1`, scheduled, sched)
		woken := f.run(letter+"-woken", "deputy-owner", f.chatOf("deputy-owner", "", "demo"), false)
		f.exec(`UPDATE ao.runs SET attended=false WHERE run_key=$1`, woken.RunKey)
		for kind, sp := range map[string]contract.WakeSpec{
			"typed chat":     f.run(letter+"-chat", "deputy-owner", f.chatOf("deputy-owner", "", ""), false),
			"done check":     f.run(letter+"-check", "deputy-owner", 0, false),
			"woken run":      woken,
			"scheduled task": f.run(letter+"-sched", "deputy-owner", scheduled, false),
			"card run":       f.run(letter+"-card", "deputy-owner", 0, true),
		} {
			if kind == "card run" { // its /work is the card's clone, which needs the project's repository
				look, notice := f.look(sp, t.TempDir())
				if look.Paranoia != filepath.Join(f.l.releases, rev) || notice != "" {
					t.Errorf("%s at %s: %+v %q", kind, letter, look, notice)
				}
				continue
			}
			got, args := f.prepare(sp)
			if m, want := mounted(args, "/paranoia"), filepath.Join(f.l.releases, rev)+" ro"; m != want || strings.Contains(got.Message, chat.SourceLine) {
				t.Errorf("%s at %s: /paranoia is %q, want %q (message %q)", kind, letter, m, want, got.Message)
			}
		}
		// the chat of a schedule is one per schedule
		f.exec(`UPDATE ao.chats SET schedule_id=NULL WHERE id=$1`, scheduled)
	}
}

// The researcher has open web: its chat about a project has an empty /work, no /paranoia, and one line in the thread.
func TestTheResearchersChatGetsNoCode(t *testing.T) {
	f := lookSetup(t)
	look, notice := f.look(f.run("k-r", "researcher", f.chatOf("researcher", "demo", ""), false), t.TempDir())
	if e, err := os.ReadDir(look.Work); err != nil || len(e) != 0 || look.Project != "" || look.Paranoia != "" || !strings.HasPrefix(notice, chat.SourceLine) || !strings.Contains(notice, "open web") {
		t.Errorf("%+v %q %v", look, notice, err)
	}
}

// A project without a repository, or no project: /work is empty and the thread shows no line, also when the workspace still holds the copy of Paranoia an older release put in /work.
func TestNoCodeToShowIsAnEmptyWorkAndNoLine(t *testing.T) {
	f := lookSetup(t)
	f.l.gs.Dir = t.TempDir()
	for _, agent := range []string{"architect", "deputy-owner"} {
		for i, project := range []string{"demo", ""} {
			sp := f.run("k-"+agent+strconv.Itoa(i), agent, f.chatOf(agent, project, ""), false)
			ws := t.TempDir()
			os.MkdirAll(filepath.Join(ws, "work"), 0o700)
			os.WriteFile(filepath.Join(ws, "work", "AGENTS.md"), []byte("an old copy of Paranoia"), 0o600)
			look, notice := f.look(sp, ws)
			if e, err := os.ReadDir(look.Work); notice != "" || look.Project != "" || look.Work == filepath.Join(ws, "work") || err != nil || len(e) != 0 {
				t.Errorf("%s, project %q: %+v %q %v", agent, project, look, notice, e)
			}
		}
	}
}

// A code host that fails or stays silent stops no run: it waits no longer than the limit, one line says why, and /work holds the box's earlier copy, named by its commit, or nothing.
func TestACodeHostThatFailsOrStaysSilentStopsNoRun(t *testing.T) {
	if lookWait != 30*time.Second {
		t.Fatalf("a turn waits %s", lookWait)
	}
	for _, silent := range []bool{false, true} {
		for _, copied := range []bool{false, true} {
			f := lookSetup(t)
			life, stop := context.WithCancel(f.ctx)
			t.Cleanup(stop) // ends the fetch that never answers
			f.l.life = life
			f.l.gs.Remote = func(context.Context, string) (gitsync.Remote, bool, error) {
				return gitsync.Remote{URL: "http://127.0.0.1:1/demo.git"}, true, nil
			}
			reason := "the code host is down"
			if silent {
				reason = "did not answer in time"
				os.WriteFile(f.l.gs.Script+".silent", nil, 0o600)
			}
			if !copied {
				f.l.gs.Dir = t.TempDir()
			}
			for agent, sp := range map[string]contract.WakeSpec{
				"architect":    f.run("k-a", "architect", f.chatOf("architect", "demo", ""), false),
				"deputy-owner": f.run("k-d", "deputy-owner", f.chatOf("deputy-owner", "demo", ""), false),
				"done check":   f.run("k-c", "deputy-owner", 0, false),
			} {
				from := time.Now()
				got, args := f.prepare(sp)
				what := agent + ", silent " + strconv.FormatBool(silent) + ", copy " + strconv.FormatBool(copied)
				work, ro := strings.CutSuffix(mounted(args, "/work"), " ro")
				if !ro || time.Since(from) > f.l.wait+15*time.Second || strings.Count(got.Notice, chat.SourceLine) != 1 || strings.Contains(got.Notice, "\n") || !strings.Contains(got.Notice, reason) {
					t.Errorf("%s: after %s, /work %q, line %q", what, time.Since(from), mounted(args, "/work"), got.Notice)
				}
				if !strings.HasPrefix(got.Message, "["+got.Notice+"]") {
					t.Errorf("%s: the message does not carry the line: %q", what, got.Message)
				}
				entries, _ := os.ReadDir(work)
				if copied && (len(entries) == 0 || gitDo(t, "-C", work, "rev-parse", "HEAD") != f.head || !strings.Contains(got.Notice, f.head[:12])) {
					t.Errorf("%s: the earlier copy is not shown with its commit: %q", what, got.Notice)
				}
				if !copied && len(entries) != 0 {
					t.Errorf("%s: /work must be empty: %v", what, entries)
				}
			}
		}
	}
}

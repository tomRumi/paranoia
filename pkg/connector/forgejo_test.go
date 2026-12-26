package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

const forgejoExe = "../../connectors/forgejo/connector"

// installExe installs the executable exe as <root>/<name>/connector, with the files beside it, the way ops/install-connectors.sh does (the test user stands in for root).
func installExe(t *testing.T, exe, name string) *Runner {
	t.Helper()
	root := t.TempDir()
	os.Chmod(root, 0o755)
	dir := filepath.Join(root, name)
	os.MkdirAll(dir, 0o755)
	entries, err := os.ReadDir(filepath.Dir(exe))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(filepath.Dir(exe), e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		n := e.Name()
		if n == filepath.Base(exe) {
			n = "connector"
		}
		os.WriteFile(filepath.Join(dir, n), b, 0o755)
	}
	return &Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}
}

// fakeForgejo is the few endpoints of the Forgejo API (15, /swagger.v1.json) the connector uses, answering with the bodies captured from a real instance (testdata/forgejo, host
// names replaced) with the fields of this fake's state filled in. Its merge rules are Forgejo's as seen live: fast-forward-only only, a protected path refused with Forgejo's own
// words, the required check read from the COMMIT STATUS (which any writer can post: the hole R20 b closes in the connector), the pinned head checked last.
type fakeForgejo struct {
	t              *testing.T
	srv            *httptest.Server
	token          string
	mu             sync.Mutex
	branches       map[string]string // name -> commit; "main" is the base
	prs            []*fakePR
	runs           []fakeRun
	statuses       map[string]string // sha -> a commit status someone posted
	fence          map[string]bool   // branch -> its request changes a protected path
	calls          []string
	merges         []map[string]any
	pullsFail      int // from the Nth listing of open requests on, Forgejo answers 500 (0: never)
	pullsSeen      int
	mergeErr       *fakeAnswer            // set: every merge is answered with it (a refusal of another kind)
	protect        []string               // the status checks the base branch's protection requires (none: an unprotected base branch)
	autoGreen      bool                   // a new request's head gets a green run (and the status its runner posts)
	workflows      []string               // workflow files in the repository (".forgejo/workflows/ci.yml"): what GET /contents/<dir> lists
	noActions      bool                   // the repository has Actions turned off (has_actions false)
	checks         map[string][]fakeCheck // sha -> the commit statuses on it (the combined status)
	comments       []map[string]any       // the comments of every merge request
	commentsDenied bool
}

type fakePR struct {
	number      int
	head, sha   string
	merged      bool
	title, body string
	created     time.Time // when the request was opened (Forgejo's created_at)
	moved       bool      // the base branch has commits the head lacks (compare head...base counts them)
	empty       bool      // the head adds nothing to the base (compare base...head counts none)
	state       string    // Forgejo's own mergeability state: "" mergeable, "checking" (computed after a push, answered 405 and mergeable false), "conflict" (the same answer for ever)
}

type fakeRun struct {
	id                          int
	workflow, event, sha, state string
}

type fakeAnswer struct {
	code int
	body any
}

func newFakeForgejo(t *testing.T) *fakeForgejo {
	f := &fakeForgejo{t: t, token: "tok-" + strconv.Itoa(os.Getpid()), branches: map[string]string{"main": "m0"}, statuses: map[string]string{}, fence: map[string]bool{}}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func tmpl(t *testing.T, name string) map[string]any {
	b, err := os.ReadFile(filepath.Join("testdata", "forgejo", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// push moves a branch (an agent's take-back through gitsync); an open request of it follows.
func (f *fakeForgejo) push(branch, sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.branches[branch] = sha
	for _, p := range f.prs {
		if p.head == branch && !p.merged {
			p.sha = sha
		}
	}
}

func (f *fakeForgejo) run(workflow, event, sha, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, fakeRun{len(f.runs) + 1, workflow, event, sha, state})
}

func (f *fakeForgejo) prJSON(p *fakePR) map[string]any {
	m := tmpl(f.t, "pull")
	m["number"], m["html_url"], m["title"], m["body"], m["merged"] = p.number, "https://forgejo.example/o/r/pulls/"+strconv.Itoa(p.number), p.title, p.body, p.merged
	m["created_at"], m["mergeable"] = p.created.UTC().Format(time.RFC3339), p.state == "" // the API shows only this bool: checking and conflict are both false
	m["state"], m["merge_commit_sha"] = map[bool]string{false: "open", true: "closed"}[p.merged], nil
	if p.merged {
		m["merge_commit_sha"] = p.sha
	}
	sha := p.sha
	if tip, ok := f.branches[p.head]; ok && p.merged { // Forgejo 15.0.11: a merged request's head.sha FOLLOWS the branch while it exists (PR 17 here); the merged head is refs/pull/N/head
		sha = tip
	}
	m["head"].(map[string]any)["ref"], m["head"].(map[string]any)["sha"], m["base"].(map[string]any)["ref"] = p.head, sha, "main"
	return m
}

func (f *fakeForgejo) branchJSON(name string) map[string]any {
	m := tmpl(f.t, "branch")
	m["name"] = name
	m["commit"].(map[string]any)["id"] = f.branches[name]
	m["enable_status_check"], m["status_check_contexts"], m["protected"] = len(f.protect) > 0, append([]string{}, f.protect...), len(f.protect) > 0
	return m
}

func (f *fakeForgejo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	say := func(code int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if body != nil {
			json.NewEncoder(w).Encode(body)
		}
	}
	if r.Header.Get("Authorization") != "token "+f.token {
		say(401, map[string]any{"message": "user does not exist"})
		return
	}
	var in map[string]any
	json.NewDecoder(r.Body).Decode(&in)
	p, ok := strings.CutPrefix(r.URL.Path, "/api/v1/repos/o/r")
	if !ok {
		say(404, tmpl(f.t, "branch-404"))
		return
	}
	switch {
	case r.Method == "GET" && p == "":
		repo := tmpl(f.t, "repo")
		if f.noActions {
			repo["has_actions"] = false
		}
		say(200, repo)
	case r.Method == "GET" && strings.HasPrefix(p, "/commits/") && strings.HasSuffix(p, "/status"):
		say(200, f.combinedStatus(strings.TrimSuffix(strings.TrimPrefix(p, "/commits/"), "/status")))
	case r.Method == "GET" && strings.HasPrefix(p, "/contents/"):
		dir, out := strings.TrimPrefix(p, "/contents/"), []any{}
		for _, w := range f.workflows {
			if strings.HasPrefix(w, dir+"/") {
				out = append(out, map[string]any{"name": strings.TrimPrefix(w, dir+"/"), "path": w, "type": "file"})
			}
		}
		if len(out) == 0 {
			say(404, tmpl(f.t, "branch-404"))
			return
		}
		say(200, out)
	case r.Method == "POST" && p == "/branches":
		name, from := in["new_branch_name"].(string), in["old_branch_name"].(string)
		if _, dup := f.branches[name]; dup {
			say(409, tmpl(f.t, "branch-post-409"))
			return
		}
		f.branches[name] = f.branches[from]
		say(201, f.branchJSON(name))
	case r.Method == "GET" && strings.HasPrefix(p, "/git/refs/pull/") && strings.HasSuffix(p, "/head"): // the refs matching a prefix, as Forgejo lists them
		n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(p, "/git/refs/pull/"), "/head"))
		if n < 1 || n > len(f.prs) {
			say(200, []any{})
			return
		}
		say(200, []any{map[string]any{"ref": "refs/pull/" + strconv.Itoa(n) + "/head", "object": map[string]any{"sha": f.prs[n-1].sha, "type": "commit"}}})
	case r.Method == "DELETE" && strings.HasPrefix(p, "/branches/"):
		delete(f.branches, strings.TrimPrefix(p, "/branches/"))
		say(204, nil)
	case r.Method == "GET" && strings.HasPrefix(p, "/branches/"):
		name := strings.TrimPrefix(p, "/branches/")
		if _, ok := f.branches[name]; !ok {
			say(404, tmpl(f.t, "branch-404"))
			return
		}
		say(200, f.branchJSON(name))
	case r.Method == "GET" && p == "/pulls":
		if f.pullsSeen++; f.pullsFail > 0 && f.pullsSeen >= f.pullsFail {
			say(500, map[string]any{"message": "boom"})
			return
		}
		out := []any{}
		for _, pr := range f.prs {
			if !pr.merged && r.URL.Query().Get("page") == "1" {
				out = append(out, f.prJSON(pr))
			}
		}
		say(200, out)
	case r.Method == "POST" && p == "/pulls":
		f.openPR(in, say)
	case r.Method == "GET" && strings.HasPrefix(p, "/pulls/main/"):
		for _, pr := range f.prs {
			if pr.head == strings.TrimPrefix(p, "/pulls/main/") {
				say(200, f.prJSON(pr))
				return
			}
		}
		say(404, tmpl(f.t, "pull-by-branch-404"))
	case r.Method == "GET" && strings.HasPrefix(p, "/pulls/") && strings.Count(p, "/") == 2 && p != "/pulls/main":
		n, _ := strconv.Atoi(strings.TrimPrefix(p, "/pulls/"))
		if n < 1 || n > len(f.prs) {
			say(404, tmpl(f.t, "pull-by-branch-404"))
			return
		}
		say(200, f.prJSON(f.prs[n-1]))
	case r.Method == "POST" && strings.HasPrefix(p, "/pulls/") && strings.HasSuffix(p, "/merge"):
		n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(p, "/pulls/"), "/merge"))
		f.merge(n, in, say)
	case r.Method == "GET" && strings.HasPrefix(p, "/compare/"): // /compare/A...B: the commits of B that A lacks
		a, b, _ := strings.Cut(strings.TrimPrefix(p, "/compare/"), "...")
		n := 0
		for _, pr := range f.prs {
			if !pr.merged && pr.sha == a && b == "main" && pr.moved {
				n = 1
			}
			if !pr.merged && pr.sha == b && a == "main" && !pr.empty {
				n = 1
			}
		}
		say(200, map[string]any{"total_commits": n})
	case r.Method == "GET" && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/comments"):
		if f.commentsDenied {
			say(403, map[string]any{"message": "token does not have at least one of required scope(s): [read:issue]"})
			return
		}
		say(200, append([]map[string]any{}, f.comments...))
	case r.Method == "POST" && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/comments"): // only the job's token posts here
		f.comments = append(f.comments, map[string]any{"user": map[string]any{"login": "forgejo-actions"}, "body": in["body"]})
		say(201, map[string]any{})
	case r.Method == "GET" && p == "/actions/runs":
		list := tmpl(f.t, "runs")
		one := list["workflow_runs"].([]any)[0].(map[string]any)
		out := []any{}
		for _, run := range f.runs {
			if run.sha == r.URL.Query().Get("head_sha") {
				m := map[string]any{}
				for k, v := range one {
					m[k] = v
				}
				m["id"], m["workflow_id"], m["event"], m["commit_sha"], m["status"] = run.id, run.workflow, run.event, run.sha, run.state
				m["html_url"] = "https://forgejo.example/o/r/actions/runs/" + strconv.Itoa(run.id)
				out = append(out, m)
			}
		}
		say(200, map[string]any{"total_count": len(out), "workflow_runs": out})
	default: // the commit status endpoints among them: the connector has no business there
		say(404, tmpl(f.t, "branch-404"))
	}
}

func (f *fakeForgejo) openPR(in map[string]any, say func(int, any)) {
	head, _ := in["head"].(string)
	if _, ok := f.branches[head]; !ok {
		say(404, map[string]any{"message": "The target couldn't be found."})
		return
	}
	for _, pr := range f.prs {
		if pr.head == head && !pr.merged {
			say(409, tmpl(f.t, "pull-post-409"))
			return
		}
	}
	pr := &fakePR{number: len(f.prs) + 1, head: head, sha: f.branches[head], title: in["title"].(string), body: in["body"].(string)}
	f.prs = append(f.prs, pr)
	if f.autoGreen {
		f.runs = append(f.runs, fakeRun{len(f.runs) + 1, "smoke.yml", "push", pr.sha, "success"})
		f.statuses[pr.sha] = "success"
	}
	say(201, f.prJSON(pr))
}

func (f *fakeForgejo) merge(n int, in map[string]any, say func(int, any)) {
	f.merges = append(f.merges, in)
	if n < 1 || n > len(f.prs) {
		say(404, tmpl(f.t, "pull-by-branch-404"))
		return
	}
	pr := f.prs[n-1]
	switch {
	case f.mergeErr != nil:
		say(f.mergeErr.code, f.mergeErr.body)
	case pr.state != "": // Forgejo (routers/api/v1/repo/pull.go): a request whose status is not Mergeable (checking, conflict, error) is answered 405 "Please try again later" alike
		say(405, tmpl(f.t, "merge-405-notmergeable"))
	case in["Do"] != "fast-forward-only":
		say(405, map[string]any{"message": "this test's Forgejo allows fast-forward-only merges only"})
	case f.fence[pr.head]:
		say(405, tmpl(f.t, "merge-405-fence"))
	case len(f.protect) > 0 && f.statuses[pr.sha] != "success": // Forgejo asks for the status only where the base branch requires one
		say(405, map[string]any{"message": "not allowed to merge [reason: Not all required status checks successful]"})
	case in["head_commit_id"] != pr.sha:
		say(409, map[string]any{"message": "head out of date"})
	default:
		f.branches["main"], pr.merged = pr.sha, true
		if in["delete_branch_after_merge"] == true && !f.otherOpen(pr) { // Forgejo's own rule: the head goes unless another unmerged request still uses it
			delete(f.branches, pr.head)
		}
		say(200, nil)
	}
}

// otherOpen: another unmerged request has the same head branch.
func (f *fakeForgejo) otherOpen(pr *fakePR) bool {
	for _, o := range f.prs {
		if o != pr && o.head == pr.head && !o.merged {
			return true
		}
	}
	return false
}

func (f *fakeForgejo) runner(t *testing.T) (*Runner, func(verb string, in map[string]any) (map[string]any, error)) {
	r := installExe(t, forgejoExe, "forgejo")
	cfg := map[string]any{"forgejo_url": f.srv.URL, "repo": "o/r"}
	return r, func(verb string, in map[string]any) (map[string]any, error) {
		out, err := r.Run(context.Background(), "forgejo", "p1", verb, in, cfg, map[string]string{"FORGEJO_TOKEN": f.token})
		if err != nil {
			return nil, err
		}
		var m map[string]any
		return m, json.Unmarshal(out, &m)
	}
}

func (f *fakeForgejo) called(part string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.Contains(c, part) {
			return true
		}
	}
	return false
}

// A card through the code profile on the fake: the branch and the request made once however often asked, the CI read from the runs, a fast-forward merge pinned to the head.
func TestTheForgejoConnectorTakesACardToMain(t *testing.T) {
	f := newFakeForgejo(t)
	f.protect = []string{"smoke / vet-build (push)"} // a repository with CI: its base branch requires the check
	_, call := f.runner(t)
	must := func(verb string, in map[string]any) map[string]any {
		t.Helper()
		m, err := call(verb, in)
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		return m
	}
	if m := must("manifest", nil); m["profile"] != "code" || fmt.Sprint(m["git"]) != fmt.Sprint(map[string]any{"url": f.srv.URL + "/o/r.git", "base": "main", "token_env": "FORGEJO_TOKEN"}) {
		t.Fatalf("manifest: %v", m)
	}
	if h := must("health", nil); h["ok"] != true {
		t.Fatalf("health: %v", h)
	}
	card := map[string]any{"card": "P1-7"}
	if b := must("branch_open", card); b["created"] != true || b["branch"] != "card/P1-7" || b["sha"] != "m0" {
		t.Fatalf("branch_open: %v", b)
	}
	if b := must("branch_open", card); b["created"] != false {
		t.Fatalf("branch_open again: %v", b)
	}
	f.push("card/P1-7", "c1")
	mr := must("mr_open", map[string]any{"card": "P1-7", "title": "a change"})
	if mr["created"] != true || mr["number"] != 1.0 || mr["sha"] != "c1" || f.prs[0].title != "P1-7: a change" || !strings.Contains(f.prs[0].body, "P1-7") {
		t.Fatalf("mr_open: %v, title %q body %q", mr, f.prs[0].title, f.prs[0].body)
	}
	if again := must("mr_open", card); again["created"] != false || again["number"] != 1.0 || len(f.prs) != 1 {
		t.Fatalf("mr_open again: %v", again)
	}
	if c := must("ci_status", card); c["state"] != CIPending {
		t.Fatalf("ci_status with no run yet: %v", c)
	}
	f.check("c1", "smoke / vet-build (push)", "smoke.yml", "push", "pending")
	if c := must("ci_status", card); c["state"] != CIPending {
		t.Fatalf("ci_status with a running run: %v", c)
	}
	f.runs[0].state = "success"
	f.checks["c1"][0].state = "success"
	f.statuses["c1"] = "success" // what the runner posts when its run ends
	c := must("ci_status", card)
	if c["state"] != CIGreen || c["url"] != mr["url"] || c["runs"].([]any)[0].(map[string]any)["url"] != "https://forgejo.example/o/r/actions/runs/1" {
		t.Fatalf("ci_status of a green run: %v", c)
	}
	if m := must("merge", map[string]any{"card": "P1-7", "sha": "c0"}); m["result"] != HeadMoved || len(f.merges) != 0 {
		t.Fatalf("merge of a head that is not the branch's: %v", m)
	}
	reviewed := map[string]any{"card": "P1-7", "sha": "c1"}
	m := must("merge", reviewed)
	if m["result"] != Merged || m["sha"] != "c1" || f.branches["main"] != "c1" {
		t.Fatalf("merge: %v, main %s", m, f.branches["main"])
	}
	if b := f.merges[0]; b["Do"] != "fast-forward-only" || b["head_commit_id"] != "c1" {
		t.Errorf("the merge request body: %v", b)
	}
	if again := must("merge", card); again["result"] != Merged || again["already"] != true || len(f.merges) != 1 {
		t.Errorf("merge asked again: %v", again)
	}
}

// ci_runs is the CI of the repository for a reader with no card (get_ci, the ci alert): the runs of the base branch's head and of every open request's head, as the Actions runs say,
// and the whole answer passes the contract's check (Runner.Run validates it). The reader (ReadCIRuns) asks the manifest first.
func TestCIRunsAnswersForTheBaseHeadAndEveryOpenRequest(t *testing.T) {
	f := newFakeForgejo(t)
	r, call := f.runner(t)
	f.branches["main"] = "m9"
	f.run("smoke.yml", "push", "m9", "success")
	for _, c := range []string{"A-1", "A-2"} {
		call("branch_open", map[string]any{"card": c})
		f.push("card/"+c, "h-"+c)
		call("mr_open", map[string]any{"card": c})
	}
	f.run("smoke.yml", "pull_request", "h-A-1", "failure")
	f.run("smoke.yml", "pull_request", "h-A-2", "running")
	got, err := ReadCIRuns(context.Background(), runnerCaller{r, f}, "p1", true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Base.Branch != "main" || got.Base.SHA != "m9" || got.Base.State != CIGreen || len(got.Base.Runs) != 1 || got.Base.Runs[0].Workflow != "smoke.yml" || got.Base.Runs[0].URL == "" || got.Base.Runs[0].Created == "" {
		t.Errorf("base: %+v", got.Base)
	}
	if len(got.PRs) != 2 || got.PRs[0].CI.State != CIRed || got.PRs[1].CI.State != CIPending || got.PRs[0].Branch != "card/A-1" || got.PRs[0].Number != 1 {
		t.Errorf("open requests: %+v", got.PRs)
	}
	if f.called("/statuses") || f.called("/status") {
		t.Errorf("the connector read a commit status: %v", f.calls)
	}
	// a reader that wants only the base branch (the ci alert) is not given, and the connector does not fetch, the requests' runs
	f.calls = nil
	got, err = ReadCIRuns(context.Background(), runnerCaller{r, f}, "p1", false)
	if err != nil || got.Base.State != CIGreen || len(got.PRs) != 0 || f.called("/pulls") {
		t.Errorf("prs=false: %+v %v; calls %v", got, err, f.calls)
	}
}

// runnerCaller adapts the test's runner to Caller: the project's connector, called by project slug.
type runnerCaller struct {
	r *Runner
	f *fakeForgejo
}

func (c runnerCaller) Call(ctx context.Context, project, verb string, in any) ([]byte, error) {
	return c.r.Run(ctx, "forgejo", project, verb, in, map[string]any{"forgejo_url": c.f.srv.URL, "repo": "o/r"}, map[string]string{"FORGEJO_TOKEN": c.f.token})
}

// The safety line: a repository whose workflows run on pull_request has no run yet when the request has just been opened. "Nothing to wait for" is only for a repository with no CI
// at the head commit (no workflow files, or Actions off); workflow files and no run is pending, never none, so the merge cannot go without the CI.
func TestWorkflowFilesAndNoRunYetIsPendingNotNone(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	card := map[string]any{"card": "P1-8"}
	call("branch_open", card)
	f.push("card/P1-8", "c8")
	call("mr_open", card)
	reviewed := map[string]any{"card": "P1-8", "sha": "c8"}
	f.workflows = []string{".forgejo/workflows/ci.yml"}
	c, err := call("ci_status", card)
	if err != nil || c["state"] != CIPending || !strings.Contains(fmt.Sprint(c["detail"]), "none has started yet") || strings.Contains(fmt.Sprint(c["detail"]), "c8") {
		t.Fatalf("workflow files and no run: %v %v", c, err)
	}
	if m, err := call("merge", reviewed); err != nil || m["result"] != CINotGreen || len(f.merges) != 0 {
		t.Fatalf("merge before the first run exists: %v %v", m, err)
	}
	f.workflows = []string{".github/workflows/ci.yml"} // a repository that keeps its workflows in .github is read too
	if c, err := call("ci_status", card); err != nil || c["state"] != CIPending {
		t.Fatalf(".github workflows and no run: %v %v", c, err)
	}
	f.noActions = true // Actions are off: the files never run
	c, err = call("ci_status", card)
	if err != nil || c["state"] != CINone {
		t.Fatalf("Actions off: %v %v", c, err)
	}
	f.noActions, f.workflows = false, nil
	m, err := call("merge", reviewed)
	if err != nil || m["result"] != Merged || !strings.Contains(fmt.Sprint(m["detail"]), "No checks are required for this repository") {
		t.Fatalf("a merge without CI says why: %v %v", m, err)
	}
}

// A repository with no CI at all: the project names no required workflow and the base branch requires no status check, so there is nothing to wait for (CI "none"): the merge goes
// on. Where the base branch does require a check, the card keeps waiting, as before. One source of truth: what the project config and Forgejo's branch protection say.
func TestNothingRequiredMeansNothingToWaitFor(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	card := map[string]any{"card": "P1-6", "sha": "c6"}
	call("branch_open", card)
	f.push("card/P1-6", "c6")
	call("mr_open", card)
	c, err := call("ci_status", card)
	if err != nil || c["state"] != CINone || c["sha"] != "c6" || !strings.Contains(fmt.Sprint(c["detail"]), "No checks are required for this repository") {
		t.Fatalf("ci_status with nothing required: %v %v", c, err)
	}
	f.protect = []string{"smoke / vet-build (push)"}
	if c, err := call("ci_status", card); err != nil || c["state"] != CIPending || !strings.Contains(fmt.Sprint(c["detail"]), "smoke / vet-build (push)") {
		t.Fatalf("ci_status with a required status check and no run: %v %v", c, err)
	}
	if m, err := call("merge", card); err != nil || m["result"] != CINotGreen || len(f.merges) != 0 {
		t.Fatalf("merge while a required check has not run: %v %v", m, err)
	}
	f.protect = nil
	m, err := call("merge", card)
	if err != nil || m["result"] != Merged || f.branches["main"] != "c6" || len(f.merges) != 1 {
		t.Fatalf("merge with nothing required: %v %v", m, err)
	}
	f.protect = nil
	call("branch_open", map[string]any{"card": "P1-5"})
	f.push("card/P1-5", "c5")
	call("mr_open", map[string]any{"card": "P1-5"})
	f.run("smoke.yml", "push", "c5", "running") // a workflow that does run is required to pass, whatever the protection says
	if c, err := call("ci_status", map[string]any{"card": "P1-5"}); err != nil || c["state"] != CIPending {
		t.Fatalf("ci_status of a run that exists: %v %v", c, err)
	}
}

// R20 b: a commit status is not proof that CI ran (any account with write access posts one). The fake's Forgejo would merge on the posted green status; the connector reads the
// runs, finds them red or missing, and does not even ask.
func TestAPostedGreenStatusDoesNotMergeARedCard(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	call("branch_open", map[string]any{"card": "P1-8"})
	f.push("card/P1-8", "c2")
	call("mr_open", map[string]any{"card": "P1-8"})
	f.statuses["c2"] = "success" // posted by the bot, or anyone who can write
	f.run("smoke.yml", "push", "c2", "failure")
	f.run("smoke.yml", "push", "old", "success") // a green run of another commit counts for nothing
	if c, err := call("ci_status", map[string]any{"card": "P1-8"}); err != nil || c["state"] != CIRed {
		t.Fatalf("ci_status: %v %v", c, err)
	}
	m, err := call("merge", map[string]any{"card": "P1-8", "sha": "c2"})
	if err != nil || m["result"] != CINotGreen || len(f.merges) != 0 || f.branches["main"] != "m0" {
		t.Fatalf("merge of a red card with a green status: %v %v (merge calls %d)", m, err, len(f.merges))
	}
}

// R17, R20 a: a request that changes a protected path, with its CI green, is the owner's: needs_owner with the link, nothing merged. Any other refusal is "refused" in Forgejo's words.
func TestAFenceRequestIsHandedToTheOwnerOnceGreen(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	call("branch_open", map[string]any{"card": "P1-9"})
	f.push("card/P1-9", "c3")
	mr, _ := call("mr_open", map[string]any{"card": "P1-9"})
	f.fence["card/P1-9"] = true
	f.run("smoke.yml", "push", "c3", "waiting")
	if m, err := call("merge", map[string]any{"card": "P1-9", "sha": "c3"}); err != nil || m["result"] != CINotGreen || len(f.merges) != 0 {
		t.Fatalf("a fence request with its CI not done is not the owner's yet: %v %v", m, err)
	}
	f.runs[0].state, f.statuses["c3"] = "success", "success"
	m, err := call("merge", map[string]any{"card": "P1-9", "sha": "c3"})
	if err != nil || m["result"] != NeedsOwner || m["url"] != mr["url"] || f.branches["main"] != "m0" || !strings.Contains(m["detail"].(string), "Changed protected files") {
		t.Fatalf("merge of a green fence request: %v %v", m, err)
	}
	f.fence["card/P1-9"] = false
	f.mergeErr = &fakeAnswer{405, map[string]any{"message": "Work in progress PRs cannot be merged"}}
	if m, err := call("merge", map[string]any{"card": "P1-9", "sha": "c3"}); err != nil || m["result"] != MergeRefused || !strings.Contains(m["detail"].(string), "Work in progress") {
		t.Fatalf("another refusal: %v %v", m, err)
	}
}

// Journey 4.3: Forgejo computes whether a request can be merged after it is opened or pushed to, and answers a merge asked meanwhile 405 "Please try again later" (the API shows
// only mergeable=false). That is a wait, not a refusal: the answer is "pending" in plain words, nothing merged, and the same call merges once Forgejo has finished.
func TestAMergeWhileForgejoIsStillCheckingWaits(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	card := map[string]any{"card": "P1-4", "sha": "c4"}
	call("branch_open", card)
	f.push("card/P1-4", "c4")
	call("mr_open", card)
	f.prs[0].created, f.prs[0].state = time.Now(), "checking"
	m, err := call("merge", card)
	if err != nil || m["result"] != MergePending || m["detail"] != "Forgejo is still checking whether pull request 1 can be merged." || f.branches["main"] != "m0" {
		t.Fatalf("merge while Forgejo checks: %v %v", m, err)
	}
	if err := Validate("merge", mustJSON(m)); err != nil {
		t.Fatalf("the pending answer is not valid: %v", err)
	}
	f.prs[0].state = ""
	if m, err := call("merge", card); err != nil || m["result"] != Merged || f.branches["main"] != "c4" {
		t.Fatalf("merge once Forgejo has checked: %v %v", m, err)
	}
}

// A rework push to an old request starts Forgejo's check again: age says nothing, git does (the base is inside the head), so it is a wait.
func TestAReworkPushToAnOldRequestWaits(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	card := map[string]any{"card": "P1-6", "sha": "c6"}
	call("branch_open", card)
	f.push("card/P1-6", "c6")
	call("mr_open", card)
	f.prs[0].created, f.prs[0].state = time.Now().Add(-48*time.Hour), "checking"
	m, err := call("merge", card)
	if err != nil || m["result"] != MergePending || f.branches["main"] != "m0" {
		t.Fatalf("merge of an old request being checked again: %v %v", m, err)
	}
}

// The merge is fast-forward-only: when the base has moved past the branch point it cannot go. Whatever Forgejo answers then (405 for ever, or HTTP 500), git is asked and the answer is base_moved.
func TestARefusedMergeAtAMovedBaseIsBaseMoved(t *testing.T) {
	for name, answer := range map[string]*fakeAnswer{"405": nil, "500": {500, map[string]any{"message": "Internal Server Error"}}} {
		t.Run(name, func(t *testing.T) {
			f := newFakeForgejo(t)
			_, call := f.runner(t)
			card := map[string]any{"card": "P1-3", "sha": "c3"}
			call("branch_open", card)
			f.push("card/P1-3", "c3")
			call("mr_open", card)
			f.prs[0].created, f.prs[0].state, f.prs[0].moved, f.mergeErr = time.Now(), "conflict", true, answer
			m, err := call("merge", card)
			d, _ := m["detail"].(string)
			if err != nil || m["result"] != BaseMoved || !strings.Contains(d, "main has moved since this branch was made") || f.branches["main"] != "m0" {
				t.Fatalf("merge of a request whose base moved: %v %v", m, err)
			}
		})
	}
}

// A head that adds nothing to the base gets Forgejo's 405 with mergeable=true for ever: refused, not pending for ever.
func TestAnEmptyRequestIsRefused(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	card := map[string]any{"card": "P1-7", "sha": "c7"}
	call("branch_open", card)
	f.push("card/P1-7", "c7")
	call("mr_open", card)
	f.prs[0].created, f.prs[0].state, f.prs[0].empty = time.Now(), "checking", true
	m, err := call("merge", card)
	d, _ := m["detail"].(string)
	if err != nil || m["result"] != MergeRefused || !strings.Contains(d, "the branch has nothing to merge") || f.branches["main"] != "m0" {
		t.Fatalf("merge of an empty request: %v %v", m, err)
	}
}

// The token goes only to the configured address, in the header: never printed (also when a call fails), never sent on through a redirect.
func TestTheTokenGoesOnlyToForgejo(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Store(true) }))
	defer other.Close()
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
	}))
	defer away.Close()
	for _, url := range []string{away.URL, "http://127.0.0.1:1"} { // one redirects, one does not answer
		cmd := exec.Command(forgejoExe, "branch_open")
		cmd.Env = []string{"PATH=/usr/bin:/bin", "FORGEJO_TOKEN=tok-s3cret"}
		cmd.Stdin = strings.NewReader(`{"card":"P1-1","config":{"forgejo_url":"` + url + `","repo":"o/r"}}`)
		out, err := cmd.CombinedOutput()
		if err == nil || strings.Contains(string(out), "s3cret") {
			t.Errorf("%s: exit %v, output %q", url, err, out)
		}
	}
	if leaked.Load() {
		t.Error("the connector followed a redirect to another address")
	}
	f := newFakeForgejo(t)
	r := installExe(t, forgejoExe, "forgejo")
	out, err := r.Run(context.Background(), "forgejo", "p1", "health", nil, map[string]any{"forgejo_url": f.srv.URL, "repo": "o/r"}, map[string]string{"FORGEJO_TOKEN": "wrong"})
	if err != nil || !strings.Contains(string(out), `"ok": false`) {
		t.Errorf("health with a token Forgejo refuses: %s %v", out, err)
	}
}

// TestContractCode is the code profile's contract test (ci/connector-contract): the Forgejo connector on the fake Forgejo, every verb, the card merged on its green run.
// AO_CONTRACT_CODE_FAULT=<verb>:<kind> runs it on the connector made to misbehave (garbage, exit, twice, merged_on_red), the controls that show the test can fail.
func TestContractCode(t *testing.T) {
	f := newFakeForgejo(t)
	f.autoGreen = true
	exe, fault := forgejoExe, os.Getenv("AO_CONTRACT_CODE_FAULT")
	if fault != "" {
		exe = misbehaving(t, fault)
	}
	checkContract(t, exe, map[string]any{"forgejo_url": f.srv.URL, "repo": "o/r"}, map[string]string{"FORGEJO_TOKEN": f.token}, true, false)
	if fault == "" && (len(f.prs) != 1 || !f.prs[0].merged) {
		t.Error("the contract's card was not merged on its green run")
	}
}

// misbehaving is the Forgejo connector behind a wrapper that spoils one verb's answer: garbage (not JSON), exit (non-zero), twice (a new request number on every call),
// merged_on_red (says merged with a red CI).
func misbehaving(t *testing.T, fault string) string {
	d := t.TempDir()
	real, _ := os.ReadFile(forgejoExe)
	os.WriteFile(filepath.Join(d, "real"), real, 0o755)
	verb, kind, _ := strings.Cut(fault, ":")
	os.WriteFile(filepath.Join(d, "connector"), []byte(`#!/usr/bin/env python3
import json, os, subprocess, sys
verb, req = sys.argv[1], sys.stdin.read()
p = subprocess.run([os.path.join(os.path.dirname(os.path.abspath(__file__)), "real"), verb], input=req, capture_output=True, text=True)
out, kind = p.stdout, `+strconv.Quote(kind)+` if verb == `+strconv.Quote(verb)+` else ""
if kind == "garbage": out = "not json"
if kind == "exit": sys.exit(3)
if kind == "twice":
    n = int(open("n").read()) + 1 if os.path.exists("n") else 1
    open("n", "w").write(str(n)); m = json.loads(out); m["number"] = n; out = json.dumps(m)
if kind == "merged_on_red":
    m = json.loads(out); m["result"] = "merged"; m["already"] = False; m["ci"] = {"state": "failure", "runs": [{"workflow": "w", "state": "failure"}]}; out = json.dumps(m)
sys.stderr.write(p.stderr); sys.stdout.write(out); sys.exit(p.returncode)
`), 0o755)
	return filepath.Join(d, "connector")
}

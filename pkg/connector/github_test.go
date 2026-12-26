package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const githubExe = "../../connectors/github/connector"

// fakeGitHub is the few endpoints of the GitHub REST API (2022-11-28) the GitHub module uses, with GitHub's rules as its documentation states them: a classic token's scopes
// in the X-OAuth-Scopes header and none for a fine-grained one; branches as git refs; pull requests found by head owner:branch; a merge that is a merge commit (no
// fast-forward), refused with 409 when the pinned sha is not the head and with 405 while a person's review is required; the commit status a separate record any writer
// posts (the connector must never read it). Ancestry is kept, so compare answers "behind" for a head the base contains.
type fakeGitHub struct {
	t          *testing.T
	srv        *httptest.Server
	mu         sync.Mutex
	tokens     map[string]string // token -> its X-OAuth-Scopes header ("-" = none: a fine-grained token)
	branches   map[string]string // name -> commit; "main" is the base
	parents    map[string][]string
	prs        []*fakePR
	runs       []fakeRun
	statuses   map[string]string // sha -> a commit status someone posted
	owners     map[string]string // branch -> GitHub's refusal of its merge while a person's review is required (405)
	push, adm  bool              // the bot's permissions on o/r
	gone       bool              // o/r was deleted
	repos      []map[string]any  // what /user/repos lists
	calls      []string
	merges     []map[string]any
	pullsFail  int // from the Nth listing of pull requests on, GitHub answers 500 (0: never)
	pullsSeen  int
	protect    []string // the status checks the base branch's protection requires (none: unprotected)
	workflows  []string // workflow files in the repository (".github/workflows/ci.yml"): what GET /contents/<dir> lists
	autoGreen  bool     // a new request's head gets a green run
	lieOnMerge bool     // a merge answers 200 but leaves the base where it was
	log        string   // the log of every failed job
	logAuth    string   // the Authorization header the log's download address was sent
	logGone    bool     // the log's store refuses the download
	logSlow    string   // the log's store never answers ("hang"), or sends the first log byte by byte ("drip")
	downloads  atomic.Int32
	noJobs     int       // the run that has no jobs
	jobs       []fakeJob // the check runs: a job of a workflow run, as the check-runs of a commit list them
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{t: t, tokens: map[string]string{"tok-classic": "repo, workflow", "tok-fine": "-", "tok-public": "public_repo, read:org"},
		branches: map[string]string{"main": "m0"}, parents: map[string][]string{}, statuses: map[string]string{}, owners: map[string]string{}, push: true, adm: true,
		repos: []map[string]any{{"full_name": "o/r", "default_branch": "main", "permissions": map[string]any{"push": true}}}}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

// slowLog serves a download the way logSlow says, without the lock: the other calls go on beside it.
func (f *fakeGitHub) slowLog(w http.ResponseWriter, r *http.Request) bool {
	if f.logSlow == "" || f.logSlow == "drip" && f.downloads.Add(1) > 1 {
		return false
	}
	for r.Context().Err() == nil {
		if f.logSlow == "drip" {
			w.Write([]byte("."))
			w.(http.Flusher).Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
	return true
}

// pushTo moves a branch to a new commit whose parent is the branch's head.
func (f *fakeGitHub) pushTo(branch, sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.parents[sha] = []string{f.branches[branch]}
	f.branches[branch] = sha
}

func (f *fakeGitHub) run(workflow, event, sha, status, conclusion string) {
	f.runs = append(f.runs, fakeRun{id: len(f.runs) + 1, workflow: workflow, event: event, sha: sha, state: status + "/" + conclusion})
}

func (f *fakeGitHub) has(tip, sha string) bool {
	if tip == sha {
		return true
	}
	for _, p := range f.parents[tip] {
		if f.has(p, sha) {
			return true
		}
	}
	return false
}

func (f *fakeGitHub) prJSON(p *fakePR) map[string]any {
	m := map[string]any{"number": p.number, "html_url": fmt.Sprintf("https://github.example/o/r/pull/%d", p.number), "head": map[string]any{"ref": p.head, "sha": p.sha},
		"base": map[string]any{"ref": "main"}, "merged_at": nil, "merge_commit_sha": nil}
	if p.merged {
		m["merged_at"], m["merge_commit_sha"] = "2026-11-19T10:00:00Z", "mc"+fmt.Sprint(p.number)
	}
	return m
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/download/") && f.slowLog(w, r) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	if strings.HasPrefix(r.URL.Path, "/download/") { // the signed address a job's log redirects to
		f.logAuth = r.Header.Get("Authorization")
		if f.logGone {
			w.WriteHeader(403)
			return
		}
		w.Write([]byte(f.log))
		return
	}
	say := func(code int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if body != nil {
			json.NewEncoder(w).Encode(body)
		}
	}
	scopes, ok := f.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	if !ok || r.Header.Get("User-Agent") == "" {
		say(401, map[string]any{"message": "Bad credentials", "documentation_url": "https://docs.github.com/rest"})
		return
	}
	if scopes != "-" {
		w.Header().Set("X-OAuth-Scopes", scopes)
	}
	w.Header().Set("X-GitHub-Api-Version-Selected", "2022-11-28")
	var in map[string]any
	json.NewDecoder(r.Body).Decode(&in)
	if strings.HasPrefix(r.URL.Path, "/repos/o/r/actions/jobs/") && strings.HasSuffix(r.URL.Path, "/logs") {
		w.Header().Set("Location", f.srv.URL+"/download/log")
		say(302, nil)
		return
	}
	switch p := r.URL.Path; {
	case p == "/user":
		say(200, map[string]any{"login": "acme-bot", "id": 7})
	case p == "/user/repos":
		var n int
		fmt.Sscan(r.URL.Query().Get("page"), &n)
		page := []map[string]any{}
		if lo := (n - 1) * 100; lo >= 0 && lo < len(f.repos) {
			page = f.repos[lo:min(lo+100, len(f.repos))]
		}
		say(200, page)
	case p == "/repos/o/r":
		f.repo(r.Method, say)
	case strings.HasPrefix(p, "/repos/o/r/") && !f.gone:
		f.repoPath(r, strings.TrimPrefix(p, "/repos/o/r"), in, say)
	default:
		say(404, map[string]any{"message": "Not Found"})
	}
}

func (f *fakeGitHub) repo(method string, say func(int, any)) {
	switch {
	case f.gone:
		say(404, map[string]any{"message": "Not Found"})
	case method == "GET":
		say(200, map[string]any{"full_name": "o/r", "html_url": "https://github.example/o/r", "default_branch": "main", "permissions": map[string]any{"push": f.push, "admin": f.adm}})
	case method == "DELETE" && f.adm:
		f.gone = true
		say(204, nil)
	default:
		say(403, map[string]any{"message": "Must have admin rights to Repository."})
	}
}

func (f *fakeGitHub) repoPath(r *http.Request, p string, in map[string]any, say func(int, any)) {
	q := r.URL.Query()
	switch {
	case strings.HasPrefix(p, "/branches/") || strings.HasPrefix(p, "/git/ref/heads/"):
		name := strings.TrimPrefix(strings.TrimPrefix(p, "/branches/"), "/git/ref/heads/")
		sha, ok := f.branches[name]
		if !ok {
			say(404, map[string]any{"message": "Not Found"})
			return
		}
		b := map[string]any{"name": name, "ref": "refs/heads/" + name, "commit": map[string]any{"sha": sha}, "object": map[string]any{"sha": sha, "type": "commit"}, "protected": false}
		if name == "main" && len(f.protect) > 0 {
			b["protected"], b["protection"] = true, map[string]any{"enabled": true, "required_status_checks": map[string]any{"enforcement_level": "everyone", "contexts": f.protect}}
		}
		say(200, b)
	case strings.HasPrefix(p, "/git/refs/heads/") && r.Method == "DELETE":
		name := strings.TrimPrefix(p, "/git/refs/heads/")
		if _, ok := f.branches[name]; !ok {
			say(422, map[string]any{"message": "Reference does not exist"})
			return
		}
		delete(f.branches, name)
		say(204, nil)
	case p == "/git/refs" && r.Method == "POST":
		name := strings.TrimPrefix(fmt.Sprint(in["ref"]), "refs/heads/")
		if _, ok := f.branches[name]; ok {
			say(422, map[string]any{"message": "Reference already exists"})
			return
		}
		f.branches[name] = fmt.Sprint(in["sha"])
		say(201, map[string]any{"ref": in["ref"], "object": map[string]any{"sha": in["sha"]}})
	case p == "/pulls" && r.Method == "GET":
		if f.pullsSeen++; f.pullsFail > 0 && f.pullsSeen >= f.pullsFail {
			say(500, map[string]any{"message": "boom"})
			return
		}
		out := []map[string]any{}
		for _, pr := range f.prs {
			if (q.Get("head") == "" || "o:"+pr.head == q.Get("head")) && (q.Get("base") == "main" || q.Get("base") == "") && (q.Get("state") == "open") == !pr.merged {
				out = append(out, f.prJSON(pr))
			}
		}
		say(200, out)
	case p == "/pulls" && r.Method == "POST":
		f.openPR(in, say)
	case strings.HasPrefix(p, "/pulls/") && strings.HasSuffix(p, "/merge") && r.Method == "PUT":
		var n int
		fmt.Sscanf(p, "/pulls/%d/merge", &n)
		f.merge(n, in, say)
	case strings.HasPrefix(p, "/contents/"):
		dir, out := strings.TrimPrefix(p, "/contents/"), []any{}
		for _, w := range f.workflows {
			if strings.HasPrefix(w, dir+"/") {
				out = append(out, map[string]any{"name": strings.TrimPrefix(w, dir+"/"), "path": w, "type": "file"})
			}
		}
		if len(out) == 0 {
			say(404, map[string]any{"message": "Not Found"})
			return
		}
		say(200, out)
	case strings.HasPrefix(p, "/actions/runs/") && strings.HasSuffix(p, "/jobs"):
		var n int
		fmt.Sscanf(p, "/actions/runs/%d/jobs", &n)
		_, concl, _ := strings.Cut(f.runs[n-1].state, "/")
		if n == f.noJobs {
			say(200, map[string]any{"jobs": []any{}})
			return
		}
		say(200, map[string]any{"jobs": []any{map[string]any{"id": n * 10, "name": "quick", "conclusion": concl, "html_url": fmt.Sprintf("https://github.example/o/r/actions/runs/%d/job/%d", n, n*10)}}})
	case p == "/actions/runs":
		out := []map[string]any{}
		for _, x := range f.runs {
			if x.sha == q.Get("head_sha") {
				st, concl, _ := strings.Cut(x.state, "/")
				out = append(out, map[string]any{"id": x.id, "path": ".github/workflows/" + x.workflow, "name": x.workflow, "event": x.event, "status": st, "conclusion": concl,
					"head_sha": x.sha, "check_suite_id": x.id, "html_url": fmt.Sprintf("https://github.example/o/r/actions/runs/%d", x.id)})
			}
		}
		say(200, map[string]any{"total_count": len(out), "workflow_runs": out})
	case strings.HasPrefix(p, "/commits/") && strings.HasSuffix(p, "/check-runs"):
		say(200, f.checkRuns(strings.TrimSuffix(strings.TrimPrefix(p, "/commits/"), "/check-runs")))
	case strings.HasPrefix(p, "/compare/"):
		base, head, _ := strings.Cut(strings.TrimPrefix(p, "/compare/"), "...")
		status := map[bool]string{true: "behind", false: "diverged"}[f.has(base, head)]
		if base == head {
			status = "identical"
		}
		behind, ahead := 0, 0
		if base == "main" {
			if !f.has(head, f.branches["main"]) {
				behind = 1
			}
			if !f.has(f.branches["main"], head) {
				ahead = 1
			}
		}
		say(200, map[string]any{"status": status, "behind_by": behind, "ahead_by": ahead})
	default:
		say(404, map[string]any{"message": "Not Found"})
	}
}

func (f *fakeGitHub) openPR(in map[string]any, say func(int, any)) {
	head := fmt.Sprint(in["head"])
	for _, pr := range f.prs {
		if pr.head == head && !pr.merged {
			say(422, map[string]any{"message": "Validation Failed", "errors": []any{map[string]any{"resource": "PullRequest", "code": "custom", "message": "A pull request already exists for o:" + head + "."}}})
			return
		}
	}
	pr := &fakePR{number: len(f.prs) + 1, head: head, sha: f.branches[head], title: fmt.Sprint(in["title"]), body: fmt.Sprint(in["body"])}
	f.prs = append(f.prs, pr)
	if f.autoGreen {
		f.runs = append(f.runs, fakeRun{id: len(f.runs) + 1, workflow: "smoke.yml", event: "pull_request", sha: pr.sha, state: "completed/success"})
	}
	say(201, f.prJSON(pr))
}

func (f *fakeGitHub) merge(n int, in map[string]any, say func(int, any)) {
	f.merges = append(f.merges, in)
	if n < 1 || n > len(f.prs) {
		say(404, map[string]any{"message": "Not Found"})
		return
	}
	pr := f.prs[n-1]
	switch {
	case in["sha"] != f.branches[pr.head]:
		say(409, map[string]any{"message": "Head branch was modified. Review and try the merge again."})
	case f.owners[pr.head] != "":
		say(405, map[string]any{"message": f.owners[pr.head]})
	case f.lieOnMerge:
		say(200, map[string]any{"sha": "mc-lie", "merged": true, "message": "Pull Request successfully merged"})
	default:
		mc := fmt.Sprintf("mc%d", n)
		f.parents[mc] = []string{f.branches["main"], pr.sha}
		f.branches["main"], pr.merged = mc, true
		say(200, map[string]any{"sha": mc, "merged": true, "message": "Pull Request successfully merged"})
	}
}

func (f *fakeGitHub) cfg() map[string]any {
	return map[string]any{"api_url": f.srv.URL, "web_url": "https://github.example", "repo": "o/r"}
}

func (f *fakeGitHub) call(t *testing.T, verb, tok string, in map[string]any, cfg map[string]any) (map[string]any, error) {
	t.Helper()
	r := installExe(t, githubExe, "github")
	slug := "p1"
	if verb == "host_check" || verb == "repo_list" {
		slug = CodeHostWork
	}
	out, err := r.Run(context.Background(), "github", slug, verb, in, cfg, map[string]string{"GITHUB_TOKEN": tok})
	if err != nil {
		return nil, err
	}
	if strings.Contains(string(out), tok) {
		t.Fatalf("%s: the answer carries the token: %s", verb, out)
	}
	var m map[string]any
	return m, json.Unmarshal(out, &m)
}

func (f *fakeGitHub) called(part string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Contains(strings.Join(f.calls, "\n"), part)
}

// The GitHub module is a code host module like Forgejo's: host_config (with its web address key, its title, its public addresses and the token to make), host_check and
// repo_list, no webhook; asked with a repository, its git address is the web address's, with x-access-token as the user name the token goes with.
func TestTheGitHubModuleIsACodeHostModule(t *testing.T) {
	r := installExe(t, githubExe, "github")
	out, err := r.Run(context.Background(), "github", CatalogWork, "manifest", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	o := ReadOffered("github", out)
	h := o.Manifest.HostConfig
	if o.Err != "" || h == nil || h.URLKey != "api_url" || h.RepoKey != "repo" || h.TokenEnv != "GITHUB_TOKEN" || h.WebURLKey != "web_url" || h.Title != "GitHub" ||
		h.APIURLFor(h.DefaultWebURL) != "https://api.github.com" || !strings.Contains(h.TokenHelp, "Contents: read and write") || !strings.Contains(h.TokenHelp, "delete_repo") {
		t.Fatalf("manifest: %s", out)
	}
	if !o.Manifest.Offers("host_check") || !o.Manifest.Offers("repo_list") || o.Manifest.Offers("webhook") {
		t.Fatalf("verbs: %v", o.Manifest.Verbs)
	}
	f := newFakeGitHub(t)
	m, err := f.call(t, "manifest", "tok-classic", nil, f.cfg())
	if err != nil || fmt.Sprint(m["git"]) != fmt.Sprint(map[string]any{"url": "https://github.example/o/r.git", "base": "main", "token_env": "GITHUB_TOKEN", "user": "x-access-token"}) {
		t.Fatalf("manifest with a repository: %v %v", m, err)
	}
}

// host_check: the bot's login; a classic token's scopes from the header, refused without repo in words that say which to make, with workflow and delete_repo said as present
// or missing; a fine-grained token's scopes null, checked per repository; an unknown token said once. It touches no repository.
func TestGitHubHostCheckReadsTheTokensScopes(t *testing.T) {
	f := newFakeGitHub(t)
	m, err := f.call(t, "host_check", "tok-classic", nil, f.cfg())
	if err != nil || m["ok"] != true || m["bot_login"] != "acme-bot" || fmt.Sprint(m["scopes"]) != "[repo workflow]" || m["api_version"] != "2022-11-28" ||
		!strings.Contains(fmt.Sprint(m["text"]), "workflow present") || !strings.Contains(fmt.Sprint(m["text"]), "delete_repo missing") {
		t.Fatalf("a classic token: %v %v", err, m)
	}
	m, _ = f.call(t, "host_check", "tok-public", nil, f.cfg())
	if m["ok"] != false || !strings.Contains(fmt.Sprint(m["text"]), "lacks the scope repo (it has public_repo, read:org): make it with repo, plus workflow for CI files") {
		t.Fatalf("a classic token without repo: %v", m)
	}
	m, _ = f.call(t, "host_check", "tok-fine", nil, f.cfg())
	if m["ok"] != true || m["scopes"] != nil || !strings.Contains(fmt.Sprint(m["text"]), "fine-grained token") {
		t.Fatalf("a fine-grained token: %v", m)
	}
	m, _ = f.call(t, "host_check", "tok-wrong", nil, f.cfg())
	if ps, _ := m["problems"].([]any); m["ok"] != false || len(ps) != 1 || !strings.Contains(fmt.Sprint(ps[0]), "401") {
		t.Fatalf("an unknown token: %v", m)
	}
	if f.called("/repos/") {
		t.Fatalf("host_check touched a repository: %v", f.calls)
	}
}

// repo_list: every page of /user/repos with the three affiliations, only what the bot may push to (archived ones left out), sorted, with the default branch.
func TestGitHubRepoListIsWhatTheBotMayPushTo(t *testing.T) {
	f := newFakeGitHub(t)
	f.repos = nil
	for i := 0; i < 130; i++ {
		f.repos = append(f.repos, map[string]any{"full_name": fmt.Sprintf("o/r%03d", 130-i), "default_branch": "trunk", "permissions": map[string]any{"push": i%2 == 0}, "archived": i == 2})
	}
	m, err := f.call(t, "repo_list", "tok-fine", nil, map[string]any{"api_url": f.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repos, _ := m["repos"].([]any)
	if len(repos) != 64 || repos[0].(map[string]any)["repo"] != "o/r002" || repos[0].(map[string]any)["default_branch"] != "trunk" {
		t.Fatalf("two pages: %d %v", len(repos), repos[:2])
	}
	if !f.called("affiliation=owner,collaborator,organization_member") || !f.called("page=2") {
		t.Fatalf("the calls: %v", f.calls)
	}
}

// A card through the code profile on the fake GitHub: one branch and one pull request however often asked, the CI read from the Actions runs, the merge pinned to the head that
// CI read with merge_method merge, and read back as "the base contains the head" (a merge commit, not a fast-forward).
func TestTheGitHubConnectorTakesACardToMain(t *testing.T) {
	f := newFakeGitHub(t)
	f.protect = []string{"smoke"} // a repository with CI: its base branch requires the check
	must := func(verb string, in map[string]any) map[string]any {
		t.Helper()
		m, err := f.call(t, verb, "tok-fine", in, f.cfg())
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		return m
	}
	if h := must("health", nil); h["ok"] != true {
		t.Fatalf("health: %v", h)
	}
	card := map[string]any{"card": "P1-7"}
	if b := must("branch_open", card); b["created"] != true || b["branch"] != "card/P1-7" || b["sha"] != "m0" || b["url"] != "https://github.example/o/r/tree/card/P1-7" {
		t.Fatalf("branch_open: %v", b)
	}
	if b := must("branch_open", card); b["created"] != false {
		t.Fatalf("branch_open again: %v", b)
	}
	f.pushTo("card/P1-7", "c1")
	mr := must("mr_open", map[string]any{"card": "P1-7", "title": "a change"})
	if mr["created"] != true || mr["number"] != 1.0 || mr["sha"] != "c1" || f.prs[0].title != "P1-7: a change" || !strings.Contains(f.prs[0].body, "P1-7") {
		t.Fatalf("mr_open: %v", mr)
	}
	if again := must("mr_open", card); again["created"] != false || again["number"] != 1.0 || len(f.prs) != 1 {
		t.Fatalf("mr_open again: %v", again)
	}
	if c := must("ci_status", card); c["state"] != CIPending {
		t.Fatalf("ci_status with no run: %v", c)
	}
	f.job("c1", "smoke", "smoke.yml", "pull_request", "in_progress/")
	if c := must("ci_status", card); c["state"] != CIPending {
		t.Fatalf("ci_status of a running run: %v", c)
	}
	f.pushTo("main", "m1") // the base moves on meanwhile: a merge commit, not a fast-forward, is the only way in
	f.runs[0].state = "completed/success"
	c := must("ci_status", card)
	if c["state"] != CIGreen || c["url"] != mr["url"] || c["runs"].([]any)[0].(map[string]any)["workflow"] != "smoke" {
		t.Fatalf("ci_status of a green run: %v", c)
	}
	if m := must("merge", map[string]any{"card": "P1-7", "sha": "c0"}); m["result"] != HeadMoved || len(f.merges) != 0 {
		t.Fatalf("merge of a head that is not the branch's: %v", m)
	}
	card = map[string]any{"card": "P1-7", "sha": "c1"}
	m := must("merge", card)
	if m["result"] != Merged || m["sha"] != "mc1" || f.branches["main"] != "mc1" || !f.has("mc1", "c1") || !f.called("/compare/mc1...c1") {
		t.Fatalf("merge: %v, main %s", m, f.branches["main"])
	}
	if b := f.merges[0]; b["sha"] != "c1" || b["merge_method"] != "merge" {
		t.Errorf("the merge's body: %v", b)
	}
	if again := must("merge", card); again["result"] != Merged || again["already"] != true || len(f.merges) != 1 {
		t.Errorf("merge asked again: %v", again)
	}
}

// ci_runs on GitHub: the Actions runs of the base branch's head and of the open pull requests' heads (the contract test only proves the verb is offered).
func TestGitHubCIRunsAnswersForTheBaseHeadAndOpenRequests(t *testing.T) {
	f := newFakeGitHub(t)
	card := map[string]any{"card": "P1-7"}
	f.call(t, "branch_open", "tok-fine", card, f.cfg())
	f.pushTo("card/P1-7", "c1")
	f.call(t, "mr_open", "tok-fine", card, f.cfg())
	f.run("smoke.yml", "push", "m0", "completed", "success")
	f.run("smoke.yml", "pull_request", "c1", "completed", "failure")
	m, err := f.call(t, "ci_runs", "tok-fine", nil, f.cfg())
	if err != nil {
		t.Fatal(err)
	}
	base, prs := m["base"].(map[string]any), m["prs"].([]any)
	if base["branch"] != "main" || base["sha"] != "m0" || base["state"] != CIGreen || len(prs) != 1 || prs[0].(map[string]any)["ci"].(map[string]any)["state"] != CIRed || prs[0].(map[string]any)["branch"] != "card/P1-7" {
		t.Fatalf("ci_runs: %v", m)
	}
	f.calls = nil
	m, err = f.call(t, "ci_runs", "tok-fine", map[string]any{"prs": false}, f.cfg())
	if err != nil || len(m["prs"].([]any)) != 0 || f.called("/pulls") {
		t.Fatalf("prs=false: %v %v; calls %v", m, err, f.calls)
	}
}

// A repository with no CI at all: no required workflow, no required status check on the base branch, so nothing to wait for (CI "none") and the merge goes on; a required check keeps waiting.
func TestGitHubNothingRequiredMeansNothingToWaitFor(t *testing.T) {
	f := newFakeGitHub(t)
	call := func(verb string) map[string]any {
		t.Helper()
		m, err := f.call(t, verb, "tok-classic", map[string]any{"card": "P1-6", "sha": "c6"}, f.cfg())
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		return m
	}
	call("branch_open")
	f.pushTo("card/P1-6", "c6")
	call("mr_open")
	if c := call("ci_status"); c["state"] != CINone || !strings.Contains(fmt.Sprint(c["detail"]), "No checks are required for this repository") {
		t.Fatalf("ci_status with nothing required: %v", c)
	}
	f.protect = []string{"smoke"}
	if c := call("ci_status"); c["state"] != CIPending || !strings.Contains(fmt.Sprint(c["detail"]), "smoke") {
		t.Fatalf("ci_status with a required check and no run: %v", c)
	}
	if m := call("merge"); m["result"] != CINotGreen || len(f.merges) != 0 {
		t.Fatalf("merge while a required check has not run: %v", m)
	}
	f.protect = nil
	if m := call("merge"); m["result"] != Merged || len(f.merges) != 1 {
		t.Fatalf("merge with nothing required: %v", m)
	}
}

// The safety line (see the Forgejo twin): workflow files at the head and no run yet is pending, never none.
func TestGitHubWorkflowFilesAndNoRunYetIsPendingNotNone(t *testing.T) {
	f := newFakeGitHub(t)
	call := func(verb string) map[string]any {
		t.Helper()
		m, err := f.call(t, verb, "tok-fine", map[string]any{"card": "P1-8", "sha": "c8"}, f.cfg())
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		return m
	}
	call("branch_open")
	f.pushTo("card/P1-8", "c8")
	call("mr_open")
	f.workflows = []string{".github/workflows/ci.yml"}
	if c := call("ci_status"); c["state"] != CIPending || !strings.Contains(fmt.Sprint(c["detail"]), "none has started yet") || strings.Contains(fmt.Sprint(c["detail"]), "c8") {
		t.Fatalf("workflow files and no run: %v", c)
	}
	if m := call("merge"); m["result"] != CINotGreen || len(f.merges) != 0 {
		t.Fatalf("merge before the first run exists: %v", m)
	}
	f.workflows = nil
	m := call("merge")
	if m["result"] != Merged || !strings.Contains(fmt.Sprint(m["detail"]), "No checks are required for this repository") {
		t.Fatalf("a merge without CI says why: %v", m)
	}
}

// The same on GitHub: a refused merge (405 "not up to date", 409) whose base has moved is base_moved, not a refusal.
func TestGitHubRefusedMergeAtAMovedBaseIsBaseMoved(t *testing.T) {
	f := newFakeGitHub(t)
	call := func(verb string) map[string]any {
		t.Helper()
		m, err := f.call(t, verb, "tok-classic", map[string]any{"card": "P1-8", "sha": "c2"}, f.cfg())
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		return m
	}
	call("branch_open")
	f.pushTo("card/P1-8", "c2")
	call("mr_open")
	f.statuses["c2"] = "success"
	f.run("smoke.yml", "push", "c2", "completed", "success")
	f.pushTo("main", "m1")
	f.owners["card/P1-8"] = "Head branch is not up to date"
	if m := call("merge"); m["result"] != BaseMoved || !strings.Contains(fmt.Sprint(m["detail"]), "main has moved") || f.branches["main"] != "m1" {
		t.Fatalf("a refused merge at a moved base: %v", m)
	}
}

// R20 a and b, R17 on GitHub: a posted green status does not merge a red run; a required workflow with no run is not green; a request waiting for a review (code owners, approving reviews) is the owner's (needs_owner,
// with the link); a head that moved after CI was read is refused by GitHub (the pinned sha) and said in its words; a 200 that leaves the base without the head is a failure.
func TestGitHubMergeIsOnlyOnGreenRunsOfThatHead(t *testing.T) {
	f := newFakeGitHub(t)
	call := func(verb string, cfg map[string]any) map[string]any {
		t.Helper()
		m, err := f.call(t, verb, "tok-classic", map[string]any{"card": "P1-8", "sha": "c2"}, cfg)
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		return m
	}
	call("branch_open", f.cfg())
	f.pushTo("card/P1-8", "c2")
	call("mr_open", f.cfg())
	f.statuses["c2"] = "success"
	f.run("smoke.yml", "push", "c2", "completed", "failure")
	f.run("smoke.yml", "push", "old", "completed", "success")
	if m := call("merge", f.cfg()); m["result"] != CINotGreen || len(f.merges) != 0 {
		t.Fatalf("merge of a red run with a green status: %v", m)
	}
	f.runs[0].state = "completed/success"
	for _, refusal := range []string{"Waiting on code owner review from o/maintainers.", "At least 1 approving review is required by reviewers with write access."} {
		f.owners["card/P1-8"] = refusal
		if m := call("merge", f.cfg()); m["result"] != NeedsOwner || m["url"] != "https://github.example/o/r/pull/1" || !strings.Contains(fmt.Sprint(m["detail"]), refusal) {
			t.Fatalf("a request waiting for a review (%s): %v", refusal, m)
		}
	}
	f.owners["card/P1-8"] = ""
	f.mu.Lock()
	f.branches["card/P1-8"] = "c3" // pushed after CI read c2: the PR's head the module reads is still c2 in this fake, GitHub's own check is the pinned sha
	f.mu.Unlock()
	if m := call("merge", f.cfg()); m["result"] != MergeRefused || !strings.Contains(fmt.Sprint(m["detail"]), "Head branch was modified") || f.branches["main"] != "m0" {
		t.Fatalf("a head that moved: %v", m)
	}
	f.branches["card/P1-8"], f.lieOnMerge = "c2", true
	if _, err := f.call(t, "merge", "tok-classic", map[string]any{"card": "P1-8", "sha": "c2"}, f.cfg()); err == nil || !strings.Contains(err.Error(), "does not contain the head") {
		t.Fatalf("a 200 whose base lacks the head: %v", err)
	}
}

// repo_delete: refused in words without admin rights, nothing deleted; with them, deleted and read back; already gone is deleted false.
func TestGitHubRepoDeleteNeedsAdmin(t *testing.T) {
	f := newFakeGitHub(t)
	f.adm = false
	if _, err := f.call(t, "repo_delete", "tok-classic", nil, f.cfg()); err == nil || !strings.Contains(err.Error(), "not an admin") || f.gone {
		t.Fatalf("without admin: %v", err)
	}
	f.adm = true
	if m, err := f.call(t, "repo_delete", "tok-classic", nil, f.cfg()); err != nil || m["deleted"] != true || !f.gone {
		t.Fatalf("with admin: %v %v", m, err)
	}
	if m, err := f.call(t, "repo_delete", "tok-classic", nil, f.cfg()); err != nil || m["deleted"] != false {
		t.Fatalf("already gone: %v %v", m, err)
	}
}

// The token goes only to the configured API address, in the header: never printed (also when a call fails), never sent on through a redirect.
func TestTheTokenGoesOnlyToGitHub(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Store(true) }))
	defer other.Close()
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusMovedPermanently)
	}))
	defer away.Close()
	for _, url := range []string{away.URL, "http://127.0.0.1:1"} {
		cmd := exec.Command(githubExe, "branch_open")
		cmd.Env = []string{"PATH=/usr/bin:/bin", "GITHUB_TOKEN=tok-s3cret"}
		cmd.Stdin = strings.NewReader(`{"card":"P1-1","config":{"api_url":"` + url + `","repo":"o/r"}}`)
		out, err := cmd.CombinedOutput()
		if err == nil || strings.Contains(string(out), "s3cret") {
			t.Errorf("%s: exit %v, output %q", url, err, out)
		}
	}
	if leaked.Load() {
		t.Error("the module followed a redirect to another address")
	}
	f := newFakeGitHub(t)
	if m, err := f.call(t, "health", "wrong", nil, f.cfg()); err != nil || m["ok"] != false {
		t.Errorf("health with a token GitHub refuses: %v %v", m, err)
	}
}

// The code profile's contract test on the GitHub module and the fake GitHub: every verb the profile requires, a card merged on its green run.
func TestContractCodeGitHub(t *testing.T) {
	f := newFakeGitHub(t)
	f.autoGreen = true
	checkContract(t, githubExe, f.cfg(), map[string]string{"GITHUB_TOKEN": "tok-fine"}, true, false)
	if len(f.prs) != 1 || !f.prs[0].merged {
		t.Error("the contract's card was not merged on its green run")
	}
}

// GitHub (or an Enterprise) at an address that does not answer is answered with class "unreachable", not a failed exit.
func TestGitHubHostCheckAtAnAddressThatDoesNotAnswerIsClassedUnreachable(t *testing.T) {
	f := newFakeGitHub(t)
	cfg := f.cfg()
	cfg["api_url"] = "http://127.0.0.1:1" // never the port of a server just closed: another test's server gets it (2026-12-23: that one answered 401)
	m, err := f.call(t, "host_check", "tok-classic", nil, cfg)
	if err != nil || m["ok"] != false || m["class"] != "unreachable" || !strings.Contains(fmt.Sprint(m["text"]), "does not answer") {
		t.Fatalf("a dead address: %v %v", err, m)
	}
}

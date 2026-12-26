package render_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// What an agent is given (design 9.1): goals, common rules, the agent's instructions and the project's, in that order, each part's hash on the run row, the inventory in ready.md, the card
// in history.md, the fact (not a how-to) as the wake message; and an answer of the owner as the message when there is one.
func TestRenderRoleAndInbox(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "render-1", "ro", "placeholder", 92)
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.projects SET goals='GOALS-TEXT' WHERE slug='demo'`)
	pool.Exec(ctx, `UPDATE ao.runs SET common_version_id=(SELECT id FROM ao.instruction_versions WHERE project_id IS NULL ORDER BY version DESC LIMIT 1) WHERE id=$1`, run) // as the engine writes it
	pool.Exec(ctx, `UPDATE ao.runs SET grant_json='{"servers":[{"name":"memrag"}],"factory_tools":["submit_result","ask_owner"]}' WHERE id=$1`, run)
	files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-1", CardUID: "uid-1"})
	if err != nil {
		t.Fatal(err)
	}
	md := string(files["config/role.md"])
	g, c, a := strings.Index(md, "GOALS-TEXT"), strings.Index(md, "Common rules"), strings.Index(md, "Your instructions (engineer)")
	if !(g >= 0 && g < c && c < a) {
		t.Fatalf("goals, common rules, agent instructions in this order: %d %d %d\n%s", g, c, a, md)
	}
	if strings.Contains(md, "Call this conversation a session") {
		t.Errorf("a card run is in no session:\n%s", md)
	}
	var role struct {
		Harness    string            `json:"harness"`
		Mode       string            `json:"mode"`
		LocalPort  int               `json:"local_port"`
		MaxTurns   int               `json:"max_turns"`
		MCP        []map[string]any  `json:"mcp"`
		RoleHashes map[string]string `json:"role_hashes"`
	}
	if err := json.Unmarshal(files["config/role.json"], &role); err != nil || role.Mode != "ro" || role.LocalPort != 8900 || role.MaxTurns != 0 {
		t.Fatalf("role.json: %v %+v", err, role)
	}
	if len(role.MCP) != 2 || role.MCP[0]["url"] != "http://127.0.0.1:8900/mcp/memrag" || role.MCP[1]["name"] != "factory" {
		t.Fatalf("the granted server and the factory tools reach the run through the forwarder: %v", role.MCP)
	}
	var stored string
	pool.QueryRow(ctx, `SELECT role_hashes::text FROM ao.runs WHERE id=$1`, run).Scan(&stored)
	for _, k := range []string{"goals", "common", "agent", "project", "role_md"} {
		if role.RoleHashes[k] == "" && k != "project" || !strings.Contains(stored, `"`+k+`"`) {
			t.Fatalf("the hash of %s is recorded: %v / %s", k, role.RoleHashes, stored)
		}
	}
	rd := string(files["inbox/ready.md"])
	if !strings.Contains(rd, "read-only") || !strings.Contains(rd, "submit_result") || !strings.Contains(rd, "memrag") || strings.Contains(rd, "<") {
		t.Fatalf("ready.md names the mode, the factory tools and the servers, and carries no angle-bracket tag (a provider answers 403 to them):\n%s", rd)
	}
	if !strings.Contains(rd, "Never alone, the owner decides: big UI or UX; architecture or data;") {
		t.Fatalf("ready.md lists the never-alone classes of the setting never_alone (Settings > Limits):\n%s", rd)
	}
	if !strings.Contains(string(files["inbox/history.md"]), "dbtest card 92") {
		t.Fatalf("history.md: %s", files["inbox/history.md"])
	}
	var msg map[string]string
	json.Unmarshal(files["inbox/msg.json"], &msg)
	if !strings.Contains(msg["text"], "entered") || msg["project"] != "demo" {
		t.Fatalf("the wake message is the fact: %v", msg)
	}
	files, err = rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-1", Message: "use blue"})
	json.Unmarshal(files["inbox/msg.json"], &msg)
	if err != nil || !strings.Contains(msg["text"], "use blue") {
		t.Fatalf("the owner's answer is the message: %v %v", err, msg)
	}
	// slice-3 review, finding 7: a run is given the goals it started with, not whatever they are now
	pool.Exec(ctx, `UPDATE ao.projects SET goals='GOALS-ONE: build carefully.' WHERE slug='demo'`)
	pool.Exec(ctx, `UPDATE ao.runs SET goals_version_id=(SELECT id FROM ao.goals_versions WHERE project_id=ao.runs.project_id ORDER BY version DESC LIMIT 1) WHERE id=$1`, run)
	pool.Exec(ctx, `UPDATE ao.projects SET goals='GOALS-TWO: build fast.' WHERE slug='demo'`)
	if files, err = rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-1"}); err != nil || !strings.Contains(string(files["config/role.md"]), "GOALS-ONE") || strings.Contains(string(files["config/role.md"]), "GOALS-TWO") {
		t.Fatalf("a run keeps the goals version it started with: %v\n%s", err, files["config/role.md"])
	}
	// slice-3 review, finding 4: a nudge was worded as the owner's answer ("The owner answered your question: Your last turn ended ...")
	files, err = rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-1", Message: "Your last turn ended and no result was submitted.", Nudge: true})
	json.Unmarshal(files["inbox/msg.json"], &msg)
	if err != nil || msg["text"] != "Your last turn ended and no result was submitted." || strings.Contains(msg["text"], "owner") {
		t.Fatalf("a nudge is the engine's words as they are, never the owner's answer: %v %v", err, msg)
	}
	if files, _ = rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-1", Message: "use blue"}); !strings.Contains(string(files["inbox/msg.json"]), "Someone answered your question: use blue") {
		t.Fatalf("an answer still says whose it is: %s", files["inbox/msg.json"])
	}
	pool.Exec(ctx, `UPDATE ao.agent_versions SET instructions_md=repeat('x', 120000) WHERE id=(SELECT agent_version_id FROM ao.runs WHERE id=$1)`, run)
	if _, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-1"}); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("a role text that cannot go on a command line is refused in words: %v", err)
	}
}

// ready.md names each memory mount with exactly the tools its grant lists and its one line (M4.1), and names the skills of the run's plan in one line (design v3 M4 §6.2): the
// harness loads them natively, so the agent is no longer told to read every SKILL.md.
func TestReadyMdNamesTheMemoryMountsAndTheSkills(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "render-mem", "ro", "placeholder", 93)
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.agent_versions SET skills='{sw-dev,ghost}'`)
	pool.Exec(ctx, `UPDATE ao.runs SET skills_commit='abc123def456789', grant_json=$2 WHERE id=$1`, run,
		`{"servers":[{"name":"project_memory","tools":["recall","learn"],"note":"project_memory: NOTE-OF-THE-MOUNT"},{"name":"shared_memory","tools":["recall"],"note":"shared_memory: read only"}],"factory_tools":["submit_result"]}`)
	files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-mem", CardUID: "uid-m"})
	if err != nil {
		t.Fatal(err)
	}
	ready := string(files["inbox/ready.md"])
	for _, want := range []string{"MCP server project_memory (each tool is called as mcp__project_memory__ followed by its name): recall, learn", "NOTE-OF-THE-MOUNT", "MCP server shared_memory", "recall\n",
		"Skills: your harness has loaded these itself (each is read-only at /skills/<name>): sw-dev, ghost.\n", "Read this file, then recall"} {
		if !strings.Contains(ready, want) {
			t.Errorf("ready.md lacks %q:\n%s", want, ready)
		}
	}
	if strings.Contains(ready, "Memory: none is given") || strings.Contains(ready, "learn, retire") || strings.Contains(ready, "SKILL.md") {
		t.Errorf("ready.md says memory is absent or shows a tool the mount does not have:\n%s", ready)
	}
}

// M5.5: a server that starts INSIDE the environment (the browser's MCP) reaches the harness by its command, and its probe is listed for the readiness check, only when the environment's image says
// it carries the server (env_versions.tools) and the run's node names the slot the project filled. An image that does not carry it gets neither (nothing is started to fail).
func TestAStdioServerIsGivenOnlyToAnEnvironmentThatCarriesIt(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "render-stdio", "ro", "placeholder", 93)
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1), node_id='n13' WHERE id=$1`, run) // QA: lists playwright
	dbtest.Slots(t, ctx, pool, "demo", `jsonb_build_object('playwright', (SELECT id FROM ao.mcp_servers WHERE name='playwright'))`)
	pool.Exec(ctx, `UPDATE ao.env_versions SET tools='[]'`)
	type role struct {
		MCP    []map[string]any `json:"mcp"`
		Probes [][]string       `json:"probes"`
	}
	render := func() role {
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-stdio", CardUID: "uid-2"})
		if err != nil {
			t.Fatal(err)
		}
		var r role
		json.Unmarshal(files["config/role.json"], &r)
		return r
	}
	if r := render(); len(r.Probes) != 0 {
		for _, m := range r.MCP {
			if m["name"] == "playwright" {
				t.Fatalf("an environment whose image does not carry the browser is given its server: %v", r.MCP)
			}
		}
	}
	pool.Exec(ctx, `UPDATE ao.env_versions SET tools='["playwright"]'`)
	r := render()
	var got map[string]any
	for _, m := range r.MCP {
		if m["name"] == "playwright" {
			got = m
		}
	}
	if got == nil || got["command"] != "sh" || len(r.Probes) != 1 || r.Probes[0][0] != "sh" {
		t.Fatalf("the environment carries the browser, the node lists the slot, the project filled it: the server and its probe are given: %v %v", r.MCP, r.Probes)
	}
	args, _ := got["args"].([]any)
	if len(args) != 2 || !strings.Contains(args[1].(string), "$HTTPS_PROXY") || strings.Contains(args[1].(string), "--no-sandbox") {
		t.Fatalf("the browser goes through the run's proxy (the environment variable), with its own sandbox on: %v", args)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET node_id='n20' WHERE id=$1`, run) // Live check lists playwright too; Propose does not
	pool.Exec(ctx, `UPDATE ao.runs SET node_id='n6' WHERE id=$1`, run)
	for _, m := range render().MCP {
		if m["name"] == "playwright" {
			t.Fatalf("a node that does not list the slot is not given the browser: %v", m)
		}
	}
}

// N1 (slice-5 recheck), the half the agent sees: the work of an rw run that is kept in git only reaches the next agent when it is committed on the card's branch, so the run is told so, in the
// common text every such run gets. A read-only run, and a project that keeps no repository (its /work is scratch), are not told it: it would be untrue.
func TestARunThatKeepsItsWorkInGitIsToldToCommitOnTheCardBranch(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		key, mode string
		no        int
		git       bool
		told      bool
	}{{"render-git-rw", "rw", 95, true, true}, {"render-git-ro", "ro", 96, true, false}, {"render-nogit-rw", "rw", 97, false, false}}
	for _, c := range cases {
		if _, _, err := dbtest.InsertRun(ctx, pool, c.key, c.mode, "placeholder", c.no); err != nil {
			t.Fatal(err)
		}
		r := &render.Renderer{Pool: pool}
		if c.git {
			r.CardBranch = func(project, cardKey string) string {
				if project != "demo" {
					return ""
				}
				return "card/" + cardKey
			}
		}
		files, err := rendered(t, ctx, pool, r, contract.WakeSpec{RunKey: c.key, CardUID: "uid-" + c.key})
		if err != nil {
			t.Fatal(err)
		}
		ready := string(files["inbox/ready.md"])
		hasBranch := regexp.MustCompile(`card/[A-Za-z0-9]+-` + fmt.Sprint(c.no)).MatchString(ready)
		if c.told && !(hasBranch && strings.Contains(ready, "Commit your work")) {
			t.Errorf("%s: an rw run of a git project must be told to commit on the card's branch:\n%s", c.key, ready)
		}
		if !c.told && (hasBranch || strings.Contains(ready, "Commit your work")) {
			t.Errorf("%s: this run keeps nothing in git or cannot write, and must not be told to commit:\n%s", c.key, ready)
		}
	}
}

// D17, reads: the recall the product made at the start is in the starting brief (ready.md) whether or not the agent ever called memory; a recall that found nothing or could not be made says so;
// a run that was not asked says nothing. The brief holds no angle-bracket tag. Needs the database: NOT SEEN on the Mac.
func TestReadyMdHoldsTheRecallOfTheStartWithoutTheAgentAskingForIt(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "render-recall", "ro", "placeholder", 94)
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET grant_json=$2 WHERE id=$1`, run, `{"servers":[{"name":"project_memory","tools":["recall","learn"],"note":"project_memory: n"}],"factory_tools":["submit_result"]}`)
	ready := func() string {
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-recall", CardUID: "uid-r"})
		if err != nil {
			t.Fatal(err)
		}
		return string(files["inbox/ready.md"])
	}
	if got := ready(); strings.Contains(got, "Memory recalled") || strings.Contains(got, "Memory was unavailable") {
		t.Errorf("a run that was not asked is told about a recall:\n%s", got)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET recall_status='ok', recall_md=$2 WHERE id=$1`, run, "Recalled from project_memory for this card:\n[memory-context source=\"harness-memory-service\"]\n[memory note #1] page/x: RECALLED-FACT\n[/memory-context]\n")
	if got := ready(); !strings.Contains(got, "RECALLED-FACT") || !strings.Contains(got, "Memory recalled for this card at the start") || strings.Contains(got, "<") {
		t.Errorf("the starting brief lacks the recall, or carries a tag:\n%s", got)
	}
	// a chat turn has no card: the brief says the recall was made for the owner's message, nowhere for "this card"
	pool.Exec(ctx, `UPDATE ao.runs SET kind='chat', card_id=NULL, project_id=NULL, node_id=NULL, stage_key=NULL, workflow_version_id=NULL, slot_pool='chat' WHERE id=$1`, run)
	if got := ready(); !strings.Contains(got, "RECALLED-FACT") || !strings.Contains(got, "recalled for your message") || strings.Contains(got, "recalled for this card") || strings.Contains(got, "the card's title") {
		t.Errorf("a chat's brief words the recall for a card:\n%s", got)
	}
	// the wake message names the run's kind (ao.runs.kind), so a harness can tell a chat turn from a card run: a chat's message is the owner's words as they are
	kindOf := func() string {
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-recall", Message: "hello there"})
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]string
		json.Unmarshal(files["inbox/msg.json"], &m)
		if m["text"] != "hello there" && m["kind"] == "chat" {
			t.Errorf("a chat's wake text is the message as it is: %v", m)
		}
		return m["kind"]
	}
	if got := kindOf(); got != "chat" {
		t.Errorf("msg.json of a chat turn has kind %q, want chat", got)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET recall_status='empty', recall_md='' WHERE id=$1`, run)
	if got := ready(); strings.Contains(got, "recalled for this card") || !strings.Contains(got, "nothing found") {
		t.Errorf("a chat's empty recall is worded for a card:\n%s", got)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET kind='step', card_id=(SELECT id FROM ao.cards ORDER BY id LIMIT 1) WHERE id=$1`, run)
	if got := ready(); !strings.Contains(got, "nothing found") {
		t.Errorf("an empty recall is not said:\n%s", got)
	}
	if got := kindOf(); got != "step" {
		t.Errorf("msg.json of a card run has kind %q, want step", got)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET recall_status='unavailable', recall_md='Memory server project_memory did not answer at the start (timeout); call recall on it yourself.' WHERE id=$1`, run)
	if got := ready(); !strings.Contains(got, "Memory was unavailable at the start") || !strings.Contains(got, "call recall on it yourself") {
		t.Errorf("an unavailable memory is not said:\n%s", got)
	}
}

// The run's ready.md lists the verdict words the graph routes on after its node (the values of the condition that follows: the Live check's are pass and fail), and nothing at a step no
// verdict condition follows (Propose leads to a gate: the role's own words apply). (DB test: runs on the box.)
func TestReadyMdListsTheVerdictWordsOfTheStepFromTheGraph(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "render-verdict", "ro", "placeholder", 94)
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1) WHERE id=$1`, run)
	ready := func(node string) string {
		pool.Exec(ctx, `UPDATE ao.runs SET node_id=$2 WHERE id=$1`, run, node)
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-verdict", CardUID: "uid-v"})
		if err != nil {
			t.Fatal(err)
		}
		return string(files["inbox/ready.md"])
	}
	if got := ready("n20"); !strings.Contains(got, "Verdict words for submit_result at this step: pass, fail.") {
		t.Errorf("the Live check's ready.md lacks the graph's words:\n%s", got)
	}
	if got := ready("n6"); strings.Contains(got, "Verdict words for submit_result at this step") {
		t.Errorf("a step no verdict condition follows has no list:\n%s", got)
	}
}

// A run is told what the gate that judges its work asks for (bundle H): a real agent cannot know the gate's evidence otherwise, and the fake harness (a contract double) reads the same words.
// The source is the gate's own config in the workflow graph; the product's seeded software workflow is the graph here.
func TestReadyMdNamesTheEvidenceTheGateAfterTheStepAsksFor(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "render-gate-ev", "ro", "placeholder", 95)
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.projects SET evidence=jsonb_build_object('kind','web','url','https://site.example') WHERE id=(SELECT project_id FROM ao.runs WHERE id=$1)`, run) // a screenshot is asked only of a web project (evidence.Asked)
	pool.Exec(ctx, `UPDATE ao.runs SET workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1) WHERE id=$1`, run)
	ready := func(node string) string {
		pool.Exec(ctx, `UPDATE ao.runs SET node_id=$2 WHERE id=$1`, run, node)
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-gate-ev", CardUID: "uid-ge"})
		if err != nil {
			t.Fatal(err)
		}
		return string(files["inbox/ready.md"])
	}
	const head = "# What the gate asks of you"
	has := func(got string, wants ...string) {
		t.Helper()
		for _, w := range wants {
			if !strings.Contains(got, w) {
				t.Errorf("ready.md lacks %q:\n%s", w, got)
			}
		}
	}
	lacks := func(got string, nots ...string) {
		t.Helper()
		for _, w := range nots {
			if strings.Contains(got, w) {
				t.Errorf("ready.md must not have %q:\n%s", w, got)
			}
		}
	}
	// n10 (Check result) is the approver of the Build gate n11 (it consumes n10): told only the reviewer's own check, never the screenshot and diff it judges
	got := ready("n10")
	has(got, head, `- reviewer_check "Reviewer ran the checks itself"`, "call the factory tool run_check", "[own-check]")
	lacks(got, "screenshot", `- diff`, "[kind:")
	// n8 (Implement) is the work step the Build gate n11 judges (its next is the agent n10): it is asked for the screenshot and the diff
	got = ready("n8")
	has(got, head, `- screenshot "Screenshots"`, "PNG, JPEG or WebP", "[kind:screenshot]", `- diff "Diff"`, "[kind:diff]")
	lacks(got, "reviewer_check", "[own-check]")
	// n6 (Propose) is followed by the Approve proposal gate n7: the report is the step's to attach; the reviewer's own read is not its to supply
	got = ready("n6")
	has(got, `- report "Proposal on the card"`, "[kind:report]")
	lacks(got, "reviewer_check", "[read-other")
	// n7 is the gate itself: the reviewer's run is told to read the target system on a server other than the one that keeps notes, and not to supply the report it judges
	got = ready("n7")
	has(got, `- reviewer_check "Reviewer read the target system"`, "read tool of an MCP server other than project_memory", "[read-other:project_memory]")
	lacks(got, `- report`, "[kind:")
	// n13 (Test) reaches the QA gate n15 through the condition n14: it is asked for the QA report (the restore point is the product's)
	got = ready("n13")
	has(got, head, `- report "QA report"`, "[kind:report]")
	lacks(got, "restore", "reviewer_check")
	// no gate asks anything of the step: no section (n3's gate asks only for optional screenshots; n20 is followed by a condition and no gate)
	for _, n := range []string{"n3", "n20"} {
		if got := ready(n); strings.Contains(got, head) {
			t.Errorf("%s: no gate asks it for evidence, but ready.md has the section:\n%s", n, got)
		}
	}
}

// The model an engineer's subagents use (fn-models): written into role.json only when the agent version names one, and the run row records what was written (main always, subagent when set).
func TestRenderSubagentModelAndResolvedModels(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	roleOf := func(key string) (map[string]any, string) {
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: key, CardUID: "uid-" + key})
		if err != nil {
			t.Fatal(err)
		}
		var role map[string]any
		if err := json.Unmarshal(files["config/role.json"], &role); err != nil {
			t.Fatal(err)
		}
		var rm string
		pool.QueryRow(ctx, `SELECT coalesce(resolved_models::text,'') FROM ao.runs WHERE run_key=$1`, key).Scan(&rm)
		return role, rm
	}
	if _, _, err := dbtest.InsertRun(ctx, pool, "sub-0", "ro", "placeholder", 93); err != nil {
		t.Fatal(err)
	}
	role, rm := roleOf("sub-0")
	if _, has := role["subagent_model"]; has || role["model"] != "fake-model" || rm != `{"main": "fake-model"}` {
		t.Fatalf("no subagent model: the key is absent and the run records only the main model: %v %s", role["subagent_model"], rm)
	}
	pool.Exec(ctx, `INSERT INTO ao.provider_models(provider_id,model) SELECT id,'fake-small' FROM ao.providers WHERE name='placeholder'`)
	pool.Exec(ctx, `UPDATE ao.agent_versions SET subagent_model='fake-small' WHERE id=(SELECT agent_version_id FROM ao.runs WHERE run_key='sub-0')`)
	hv := `(SELECT harness_version_id FROM ao.runs WHERE run_key='sub-0')`
	pool.Exec(ctx, `UPDATE ao.harness_versions SET name='other-'||id WHERE id=`+hv)
	role, rm = roleOf("sub-0")
	if _, has := role["subagent_model"]; has || rm != `{"main": "fake-model"}` {
		t.Fatalf("a harness that does not use a subagent model is not told one, and the run does not claim it: %v %s", role["subagent_model"], rm)
	}
	pool.Exec(ctx, `UPDATE ao.harness_versions SET name='claude' WHERE id=`+hv)
	role, rm = roleOf("sub-0")
	if role["subagent_model"] != "fake-small" || rm != `{"main": "fake-model", "subagent": "fake-small"}` {
		t.Fatalf("a subagent model is passed in role.json and recorded on the run: %v %s", role["subagent_model"], rm)
	}
}

// fn-envsecrets: the run's ready.md names the tool credential files its grant gives (names only: the values are in the files), and says nothing of secret files when it has none. (DB test.)
func TestReadyMdNamesTheRunsSecretFilesByNameOnly(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "render-files", "rw", "placeholder", 95)
	if err != nil {
		t.Fatal(err)
	}
	ready := func(grant string) string {
		pool.Exec(ctx, `UPDATE ao.runs SET grant_json=$2 WHERE id=$1`, run, grant)
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-files", CardUID: "uid-f"})
		if err != nil {
			t.Fatal(err)
		}
		return string(files["inbox/ready.md"])
	}
	got := ready(`{"factory_tools":["submit_result"],"files":[{"file":"admin-user","ref":{"name":"demo-login-user"}},{"file":"admin-password","ref":{"name":"demo-login-pass"}}]}`)
	if !strings.Contains(got, "Secret files (read-only") || !strings.Contains(got, "/run/secrets/admin-user, /run/secrets/admin-password") {
		t.Errorf("ready.md does not name the run's secret files:\n%s", got)
	}
	if strings.Contains(got, "demo-login") {
		t.Errorf("ready.md names the vault entries, not just the files:\n%s", got)
	}
	if got := ready(`{"factory_tools":["submit_result"]}`); strings.Contains(got, "Secret files") {
		t.Errorf("a run with no secret file is told of some:\n%s", got)
	}
}

// rendered renders the run as the launcher does after the grant opened: the grant records the run's plan first (pkg/broker RecordGrant), the render reads it.
func rendered(t testing.TB, ctx context.Context, pool dbtest.PlanDB, r *render.Renderer, sp contract.WakeSpec) (map[string][]byte, error) {
	t.Helper()
	dbtest.RecordPlan(t, ctx, pool, sp.RunKey)
	return r.Render(ctx, sp)
}

// Design v3 M4 §3.3: the render reads the plan the grant recorded and never computes it again, so an edit after the grant does not change what the run is told or starts; a run
// with no recorded plan is not rendered as one with no tools: the render fails in words.
func TestTheRenderReadsThePlanTheGrantRecorded(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "render-plan", "ro", "placeholder", 96)
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1), node_id='n13' WHERE id=$1`, run) // QA: lists playwright
	dbtest.Slots(t, ctx, pool, "demo", `jsonb_build_object('playwright', (SELECT id FROM ao.mcp_servers WHERE name='playwright'))`)
	pool.Exec(ctx, `UPDATE ao.env_versions SET tools='["playwright"]'`)
	browser := func(files map[string][]byte) bool {
		var r struct {
			MCP []map[string]any `json:"mcp"`
		}
		json.Unmarshal(files["config/role.json"], &r)
		for _, m := range r.MCP {
			if m["name"] == "playwright" {
				return true
			}
		}
		return false
	}
	sp := contract.WakeSpec{RunKey: "render-plan", CardUID: "uid-p"}
	files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, sp) // the grant opens: the plan is recorded
	if err != nil || !browser(files) {
		t.Fatalf("the recorded plan gives the browser: %v", err)
	}
	pool.Exec(ctx, `UPDATE ao.env_versions SET tools='[]'`) // an edit after the grant: a plan computed now would leave the browser out
	if files, err = (&render.Renderer{Pool: pool}).Render(ctx, sp); err != nil || !browser(files) {
		t.Fatalf("an edit after the grant changed the render: %v", err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET plan=NULL WHERE id=$1`, run)
	if _, err := (&render.Renderer{Pool: pool}).Render(ctx, sp); err == nil || !strings.Contains(err.Error(), "no recorded plan") {
		t.Fatalf("a run with no recorded plan must not render as one with no tools: %v", err)
	}
}

// Real run 3 (problem 9): the Build gate asked a project whose evidence kind is files for Screenshots, so the engineer drew a PNG of a text. What a gate asks follows the project's evidence kind: a
// screenshot is asked only of a project that declares web (or none yet); the diff and the reviewer's own check are asked of every kind.
func TestTheGateBriefFollowsTheProjectsEvidenceKind(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "render-gate-kind", "ro", "placeholder", 94)
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET node_id='n8', workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1) WHERE id=$1`, run)
	ready := func(kind string) string {
		if _, err := pool.Exec(ctx, `UPDATE ao.projects SET evidence=CASE WHEN $1='' THEN '{}'::jsonb ELSE jsonb_build_object('kind',$1::text) END WHERE id=(SELECT project_id FROM ao.runs WHERE id=$2)`, kind, run); err != nil {
			t.Fatal(err)
		}
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-gate-kind", CardUID: "uid-gk"})
		if err != nil {
			t.Fatal(err)
		}
		return string(files["inbox/ready.md"])
	}
	for _, kind := range []string{"files", "FILES "} {
		got := ready(kind)
		if strings.Contains(got, "screenshot") || strings.Contains(got, "[kind:screenshot]") {
			t.Errorf("a %q project is asked for a screenshot:\n%s", kind, got)
		}
		if !strings.Contains(got, `- diff "Diff"`) {
			t.Errorf("a %q project is still asked for the diff:\n%s", kind, got)
		}
	}
	for _, kind := range []string{"web", ""} {
		if got := ready(kind); !strings.Contains(got, `- screenshot "Screenshots"`) {
			t.Errorf("a %q project is asked for the screenshot:\n%s", kind, got)
		}
	}
}

// 9C: a run whose provider key the broker holds is given the broker's model route as its base URL; a run with no key in its grant keeps the provider's own.
func TestTheBaseUrlOfARunWhoseKeyTheBrokerHoldsIsTheBrokersModelRoute(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dbtest.InsertRun(ctx, pool, "mk-1", "ro", "placeholder", 94); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.providers SET base_url='https://models.example/api/v1', auth='bearer' WHERE name='placeholder'`)
	baseOf := func(grant string) any {
		pool.Exec(ctx, `UPDATE ao.runs SET grant_json=$1::jsonb WHERE run_key='mk-1'`, grant)
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "mk-1", CardUID: "uid-mk"})
		if err != nil {
			t.Fatal(err)
		}
		var role map[string]any
		if err := json.Unmarshal(files["config/role.json"], &role); err != nil {
			t.Fatal(err)
		}
		return role["base_url"]
	}
	if got := baseOf(`{"provider":{"proxied":true}}`); got != "http://127.0.0.1:8900/model" {
		t.Errorf("a key the broker holds: base_url %v", got)
	}
	if got := baseOf(`{"provider":{}}`); got != "https://models.example/api/v1" {
		t.Errorf("a grant that does not proxy: base_url %v", got)
	}
}

// The harness gets its tool call timeout from the Limits page: a longer research wait gives a longer limit, with no change in the code.
func TestTheToolTimeoutOfARunFollowsTheResearchWait(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dbtest.InsertRun(ctx, pool, "render-limit", "ro", "placeholder", 96); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ research, want int }{{20, 20*60 + 360}, {45, 45*60 + 360}} {
		if _, err := pool.Exec(ctx, `INSERT INTO ao.settings(key,value) VALUES ('research_wait_minutes',to_jsonb($1::int)),('ssh_timeout_seconds','60')
			ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`, c.research); err != nil {
			t.Fatal(err)
		}
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-limit", CardUID: "uid-1"})
		if err != nil {
			t.Fatal(err)
		}
		var role struct {
			Timeout int `json:"tool_timeout_seconds"`
		}
		if err := json.Unmarshal(files["config/role.json"], &role); err != nil || role.Timeout != c.want {
			t.Fatalf("research wait %d min: tool_timeout_seconds %d, want %d (%v)", c.research, role.Timeout, c.want, err)
		}
	}
}

// A judging step of a card that runs without a step is told which and why (PAR-56); the step that does the work is not.
func TestReadyMdNamesTheStepsLeftOutToTheStepThatJudges(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, card, err := dbtest.InsertRun(ctx, pool, "render-left-out", "ro", "placeholder", 96)
	if err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`WITH v AS (INSERT INTO ao.workflow_versions(workflow_id, version, graph, graph_sha256, note, created_by)
		SELECT w.id, cur.version+1, jsonb_set(cur.graph, '{nodes}', (SELECT jsonb_agg(CASE WHEN n->>'id'='n13' THEN jsonb_set(n, '{cfg}', (n->'cfg') || '{"runs":"per_card","needed_when":"the change can be seen"}') ELSE n END ORDER BY i)
			FROM jsonb_array_elements(cur.graph->'nodes') WITH ORDINALITY AS t(n,i))), 'per-card', 'per card', cur.created_by
		FROM ao.workflows w JOIN ao.workflow_versions cur ON cur.id=w.current_version_id WHERE w.slug='software' RETURNING id)
		UPDATE ao.runs SET workflow_version_id=(SELECT id FROM v) WHERE id=$1`, run)
	x(`UPDATE ao.cards SET step_choice='{"off":["n13"],"when":{"n13":"the change can be seen"},"answers":{"n13":"nothing to see"},"reason":"a typo"}' WHERE id=$1`, card)
	ready := func(node string) string {
		x(`UPDATE ao.runs SET node_id=$2 WHERE id=$1`, run, node)
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "render-left-out", CardUID: "uid-lo"})
		if err != nil {
			t.Fatal(err)
		}
		return string(files["inbox/ready.md"])
	}
	got := ready("n10")
	for _, want := range []string{"# Steps this card runs without", "Why: a typo", `needed when "the change can be seen"; answered: nothing to see`, "escalate and name the step"} {
		if !strings.Contains(got, want) {
			t.Errorf("ready.md lacks %q:\n%s", want, got)
		}
	}
	if got := ready("n8"); strings.Contains(got, "runs without") {
		t.Errorf("the step that does the work is told:\n%s", got)
	}
}

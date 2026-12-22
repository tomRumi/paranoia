package broker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/render"
)

// D17, reads: at the start of a run the product recalls for the card, through the run's own socket and token, and keeps the answer on the run; the agent never has to call memory for its brief to
// hold it. The recall is the run's own call (a tool_calls row, the run's agent's token), a back end that fails is recorded and holds nothing back, and asking twice asks once.
// Needs the database: NOT SEEN on the Mac.
func TestTheStartOfARunRecallsForTheCardAsTheRunsOwnAgent(t *testing.T) {
	w, mb := memoryWorld(t, "rw")
	mb.recallAnswer = "[wiki: not built for ao-p-demo]\n[memory note #ab12cd34 unverified] page/home: the logo is an svg"
	w.serve()
	o := &Opener{Pool: w.pool}
	sp := contract.WakeSpec{RunKey: w.key}
	if err := o.Recall(context.Background(), sp, w.dir); err != nil {
		t.Fatal(err)
	}
	if got := w.q(`(SELECT recall_status FROM ao.runs WHERE id=$1)`, w.runID); got != "ok" {
		t.Fatalf("recall_status = %q", got)
	}
	md := w.q(`(SELECT recall_md FROM ao.runs WHERE id=$1)`, w.runID)
	for _, want := range []string{"Recalled from project_memory", "page/home: the logo is an svg", "[memory-context source=\"harness-memory-service\""} {
		if !strings.Contains(md, want) {
			t.Errorf("the recall text lacks %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "not built for") {
		t.Errorf("an empty-state line reached the brief:\n%s", md)
	}
	if q := mb.calls[0]["query"]; q == nil || !strings.Contains(q.(string), "dbtest card 900") {
		t.Errorf("the query is the card's text: %v", mb.calls[0])
	}
	if w.calls("recall", "ok") != "3" { // project, agent and shared notebooks, each as a call of the run
		t.Errorf("the recalls are the run's own calls: %s", w.calls("recall", "ok"))
	}
	for _, a := range mb.auth {
		if a != "Bearer run-token-engineer-ao-p-demo" && a != "Bearer agent-token-ao-a-engineer" && a != "Bearer read-token-ao-shared" {
			t.Errorf("the recall presented %q, which is not one of the run's own tokens", a)
		}
	}
	if err := o.Recall(context.Background(), sp, w.dir); err != nil || w.calls("recall", "ok") != "3" {
		t.Errorf("a second ask asked again: %v %s", err, w.calls("recall", "ok"))
	}
}

// A chat run has no card: its recall query is the chat's newest owner message, asked through the same path as a card's text (one rule), and the starting brief shows it as it shows a card run's.
// Needs the database: NOT SEEN on the Mac.
func TestAChatRunRecallsForTheChatsNewestOwnerMessage(t *testing.T) {
	w, mb := memoryWorld(t, "ro")
	mb.recallAnswer = "[memory note #ab12cd34 unverified] page/home: the logo is an svg"
	ctx := context.Background()
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := w.pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`INSERT INTO ao.chats(agent_id, created_by) SELECT agent_id, (SELECT id FROM ao.actors ORDER BY id LIMIT 1) FROM ao.runs WHERE id=$1`, w.runID)
	x(`INSERT INTO ao.messages(chat_id, role, body, client_key, created_by) SELECT c.id, 'user', 'an older question about the nightly backup', 'k1', c.created_by FROM ao.chats c`)
	x(`INSERT INTO ao.messages(chat_id, role, body, client_key, created_by) SELECT c.id, 'agent', 'the agent answered', NULL, c.agent_id FROM ao.chats c`)
	x(`INSERT INTO ao.messages(chat_id, role, body, client_key, created_by) SELECT c.id, 'user', 'why is the logo an svg on the home page', 'k2', c.created_by FROM ao.chats c`)
	x(`UPDATE ao.runs SET kind='chat', card_id=NULL, project_id=NULL, node_id=NULL, stage_key=NULL, workflow_version_id=NULL, slot_pool='chat', chat_id=(SELECT id FROM ao.chats) WHERE id=$1`, w.runID)
	w.serve()
	if err := (&Opener{Pool: w.pool}).Recall(ctx, contract.WakeSpec{RunKey: w.key}, w.dir); err != nil {
		t.Fatal(err)
	}
	if got := w.q(`(SELECT recall_status FROM ao.runs WHERE id=$1)`, w.runID); got != "ok" {
		t.Fatalf("a chat run's recall_status = %q, want ok", got)
	}
	if len(mb.calls) == 0 || mb.calls[0]["query"] != "why is the logo an svg on the home page" {
		t.Errorf("the query is the newest owner message: %v", mb.calls)
	}
	if md := w.q(`(SELECT recall_md FROM ao.runs WHERE id=$1)`, w.runID); !strings.Contains(md, "page/home: the logo is an svg") {
		t.Errorf("the recall text: %s", md)
	}
}

// A memory that cannot answer is recorded as unavailable and does not fail the start.
func TestARecallThatFailsIsRecordedAndHoldsNothingBack(t *testing.T) {
	w, mb := memoryWorld(t, "rw")
	mb.failRecall = true
	w.serve()
	if err := (&Opener{Pool: w.pool}).Recall(context.Background(), contract.WakeSpec{RunKey: w.key}, w.dir); err != nil {
		t.Fatalf("a failing memory failed the start: %v", err)
	}
	if got := w.q(`(SELECT recall_status FROM ao.runs WHERE id=$1)`, w.runID); got != "unavailable" {
		t.Fatalf("recall_status = %q", got)
	}
	if md := w.q(`(SELECT recall_md FROM ao.runs WHERE id=$1)`, w.runID); !strings.Contains(md, "call recall on it yourself") {
		t.Errorf("the brief does not tell the agent to recall itself:\n%s", md)
	}
}

// D17, writes: what a run learned is counted from the gateway's own record of its learn calls, not from the agent's words; a run that wrote nothing reads 0 ("learned nothing" on the card).
func TestTheNotesARunWroteAreCountedFromTheGatewaysRecord(t *testing.T) {
	w, _ := memoryWorld(t, "rw")
	envWithLogin(t, w)
	w.serve()
	notes := func() string { return w.q(`(SELECT notes_written FROM ao.run_memory WHERE run_id=$1)`, w.runID) }
	if notes() != "0" {
		t.Fatalf("a run that called nothing: %s", notes())
	}
	proj := w.session("project_memory")
	callTool(t, proj, "recall", map[string]any{"query": "x"})
	if notes() != "0" {
		t.Fatalf("a recall is not a note: %s", notes())
	}
	for _, txt := range []string{"page/a: one fact", "page/b: another fact"} {
		if _, err := callTool(t, proj, "learn", map[string]any{"text": txt}); err != nil {
			t.Fatal(err)
		}
	}
	callTool(t, proj, "learn", map[string]any{"text": "login: the user is " + toolUser}) // refused before it leaves: not a note
	if notes() != "2" {
		t.Fatalf("two notes went through: %s", notes())
	}
	w.pool.Exec(context.Background(), `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status) VALUES ($1,'project_memory','fact_add','read',true,'ok')`, w.runID) // no run is shown fact_add: not a note of the run's
	if notes() != "2" {
		t.Fatalf("fact_add counted as a note: %s", notes())
	}
}

// An error text is cut for the run's record (a Postgres text column): the cut is by rune, so a long non-ASCII text never leaves half a character that the UPDATE would refuse. No database.
func TestAnErrorTextIsCutByRuneNotByByte(t *testing.T) {
	for _, in := range []string{strings.Repeat("é", 200), "a" + strings.Repeat("é", 200)} { // the second puts byte 160 inside a character
		got := firstLine(in + "\nsecond line")
		if !utf8.ValidString(got) {
			t.Fatalf("the cut left invalid UTF-8: %q", got)
		}
		if n := utf8.RuneCountInString(got); n != 160 {
			t.Errorf("cut to %d runes, want 160", n)
		}
	}
	if got := firstLine("  short\nmore"); got != "short" {
		t.Errorf("got %q", got)
	}
}

type alreadyOpen struct{}

func (alreadyOpen) Open(context.Context, contract.WakeSpec, string) error { return nil }
func (alreadyOpen) RunEnv(context.Context, contract.WakeSpec) (contract.RunSecrets, error) {
	return contract.RunSecrets{}, nil
}
func (alreadyOpen) Result(context.Context, string) (json.RawMessage, error) { return nil, nil }

// D17, reads, end to end: the launcher's Prepare (real Walls with the real recall and the real renderer, a podman that says yes, a broker already serving the run's socket) leaves a ready.md that
// holds what memory knew about the card, although the agent never called memory. Delete the Recall call in Walls.Prepare (pkg/launcher/walls.go) or its wiring in cmd/ao/walls.go and this fails.
// Needs the database: NOT SEEN on the Mac.
func TestPrepareLeavesAReadyMdThatHoldsTheRecallAlthoughTheAgentNeverCalledMemory(t *testing.T) {
	w, mb := memoryWorld(t, "rw")
	mb.recallAnswer = "[memory note #ab12cd34 unverified] page/home: the logo is an svg"
	w.serve()
	root := t.TempDir()
	stub := filepath.Join(root, "podman")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ncase \"$1 $2\" in 'network inspect') echo 10.91.100.0/24;; esac\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "lists"), 0o755)
	o := &Opener{Pool: w.pool}
	rd := &render.Renderer{Pool: w.pool}
	l := &launcher.Walls{Step: launcher.Step{Podman: stub, RunDir: filepath.Join(root, "runs"), Instance: "t", Render: rd.Render},
		Net:        launcher.NetConfig{Base: "10.91", First: 100, Last: 200, Squid: "squid", ListsDir: filepath.Join(root, "lists")},
		SocketRoot: filepath.Dir(w.dir), Broker: alreadyOpen{}, Recall: o.Recall}
	sp := contract.WakeSpec{RunKey: w.key, Name: filepath.Base(w.dir), Image: "img", Verb: "start", Mode: "rw", Instance: "t"}
	if _, err := l.Prepare(context.Background(), sp); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "runs", sp.Name, "inbox", "ready.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "page/home: the logo is an svg") || !strings.Contains(string(b), "Recalled from project_memory") {
		t.Errorf("ready.md does not hold the recall:\n%s", b)
	}
	if strings.Contains(string(b), "<memory-context") {
		t.Errorf("an angle-bracket memory tag is in ready.md")
	}
}

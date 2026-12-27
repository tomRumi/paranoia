package broker

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent_orchestrator/pkg/contract"
)

// chatRun puts the run in a chat of the deputy-owner, so a held call has a thread to be shown in.
func chatRun(t *testing.T, w *world) int64 {
	t.Helper()
	var chatID int64
	if err := w.pool.QueryRow(context.Background(), `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, a.id FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`).Scan(&chatID); err != nil {
		t.Fatal(err)
	}
	w.exec(t, `UPDATE ao.runs SET chat_id=$2 WHERE id=$1`, w.runID, chatID)
	return chatID
}

var memoryCalls = []struct {
	server, tool string
	args         map[string]any
	writes       bool
}{
	{"project_memory", "learn", map[string]any{"text": "page/x: a fact"}, true},
	{"agent_memory", "learn", map[string]any{"text": "a note of mine"}, true},
	{"agent_memory", "retire", map[string]any{"id": "ab12cd34"}, true},
	{"project_memory", "recall", map[string]any{"query": "page"}, false},
	{"agent_memory", "recall", map[string]any{"query": "page"}, false},
	{"shared_memory", "recall", map[string]any{"query": "page"}, false},
}

// PAR-178: after open web, in a session with held writes and after research, a memory note is a change like any other: learn and retire are set aside, whatever the switch for tool
// servers says; recall is served.
func TestAHeldChatRunsMemoryWritesAreSetAside(t *testing.T) {
	const tools = `INSERT INTO ao.settings(key,value) VALUES ('deputy_after_research_toolservers','true')`
	for _, c := range []struct {
		name, flags, settings string
		held                  bool
	}{
		{"open web", `open_egress=true, attended=true`, "", true},
		{"open web, the switch on", `open_egress=true, attended=true`, tools, true},
		{"held writes", `writes_held=true`, "", true},
		{"held writes, the switch on", `writes_held=true`, tools, true},
		{"after research", `research_marked=true`, "", true},
		{"after research, tool servers allowed", `research_marked=true`, tools, true},
		{"none of the three", `attended=true`, "", false},
	} {
		for _, mode := range []string{"ro", "rw"} {
			t.Run(c.name+" "+mode, func(t *testing.T) {
				w, mb := memoryWorld(t, mode)
				chatID := chatRun(t, w)
				w.exec(t, `UPDATE ao.runs SET `+c.flags+` WHERE id=$1`, w.runID)
				if c.settings != "" {
					w.exec(t, c.settings)
				}
				w.serve()
				held := 0
				for _, m := range memoryCalls {
					before := len(mb.calls)
					res, err := callTool(t, w.session(m.server), m.tool, m.args)
					if err != nil || res.IsError {
						t.Fatalf("%s.%s: %v %s", m.server, m.tool, err, textOf(res))
					}
					want := c.held && m.writes
					if want {
						held++
					}
					if reached := len(mb.calls) > before; reached == want || strings.HasPrefix(textOf(res), "set aside; not in memory") != want {
						t.Errorf("%s.%s reached memory %v, want set aside %v: %s", m.server, m.tool, reached, want, textOf(res))
					}
				}
				if got := w.q(`(SELECT count(*) FROM ao.proposals WHERE chat_id=$1 AND source='toolserver' AND kind='note' AND status='queued')`, chatID); got != strconv.Itoa(held) {
					t.Errorf("%s queued notes, want %d", got, held)
				}
				if got := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND status='refused' AND tool<>'server/discover')`, w.runID); got != strconv.Itoa(held) {
					t.Errorf("%s rows on the run page, want %d", got, held)
				}
			})
		}
	}
}

// A note is written only when the app claims it after the deputy-owner kept it (status sending): a waiting, kept-but-unclaimed or dropped one never is.
func TestASetAsideNoteIsRunOnlyWhenBeingSent(t *testing.T) {
	ctx := context.Background()
	w, mb := memoryWorld(t, "rw")
	chatID := chatRun(t, w)
	w.exec(t, `UPDATE ao.runs SET research_marked=true WHERE id=$1`, w.runID)
	w.serve()
	if res, err := callTool(t, w.session("project_memory"), "learn", map[string]any{"text": "page/x: a fact"}); err != nil || res.IsError {
		t.Fatalf("%v %s", err, textOf(res))
	}
	var id int64
	if err := w.pool.QueryRow(ctx, `SELECT id FROM ao.proposals WHERE chat_id=$1`, chatID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"queued", "kept", "dropped"} {
		w.exec(t, `UPDATE ao.proposals SET status=$2 WHERE id=$1`, id, status)
		if _, err := w.b.RunProposal(ctx, id); err == nil {
			t.Errorf("a %s note was run", status)
		}
	}
	if len(mb.calls) != 0 {
		t.Fatalf("memory was reached: %v", mb.calls)
	}
	w.exec(t, `UPDATE ao.proposals SET status='sending' WHERE id=$1`, id)
	if _, err := w.b.RunProposal(ctx, id); err != nil {
		t.Fatal(err)
	}
	if len(mb.calls) != 1 || mb.last()["text"] != "page/x: a fact" {
		t.Errorf("memory got %v", mb.calls)
	}
}

// A held run with no chat has nowhere to be told: its note is refused, the switch for tool servers notwithstanding.
func TestAHeldNoteOfARunWithoutAChatIsRefused(t *testing.T) {
	w, mb := memoryWorld(t, "rw")
	w.exec(t, `UPDATE ao.runs SET research_marked=true WHERE id=$1`, w.runID)
	w.exec(t, `INSERT INTO ao.settings(key,value) VALUES ('deputy_after_research_toolservers','true')`)
	w.serve()
	res, err := callTool(t, w.session("agent_memory"), "learn", map[string]any{"text": "x"})
	if err != nil || !res.IsError || !strings.Contains(textOf(res), "not made") || len(mb.calls) != 0 {
		t.Fatalf("%v %s %v", err, textOf(res), mb.calls)
	}
}

// A note that cannot be kept is refused at once with the reason and a row on the run page, never set aside; a run whose notes are not held learns as before.
func TestANoteThatCannotBeKeptIsRefusedNotProposed(t *testing.T) {
	for _, c := range []struct {
		name, text, want string
		unreadable       bool
	}{
		{"a secret of the run", "page/x: the password is " + toolPass, "secret values", false},
		{"an unreadable secret", "page/x: a fact", "could not be read", true},
		{"too large to show", "page/x: " + strings.Repeat("long ", 2000), "too large", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, mb := memoryWorld(t, "rw")
			envWithLogin(t, w)
			chatID := chatRun(t, w)
			w.exec(t, `UPDATE ao.runs SET open_egress=true, attended=true WHERE id=$1`, w.runID)
			w.serve()
			proj := w.session("project_memory")
			if c.unreadable {
				w.bao.mu.Lock()
				delete(w.bao.data, "projects/demo/browser-admin")
				w.bao.mu.Unlock()
				w.b.Vault.Forget("projects", "demo/browser-admin")
			}
			res, err := callTool(t, proj, "learn", map[string]any{"text": c.text})
			if err != nil || !res.IsError || !strings.Contains(textOf(res), c.want) || !strings.Contains(textOf(res), "not made") {
				t.Fatalf("%v %q", err, textOf(res))
			}
			if got := w.q(`(SELECT count(*) FROM ao.proposals WHERE chat_id=$1)`, chatID); got != "0" || len(mb.calls) != 0 {
				t.Errorf("%s proposals, memory got %v", got, mb.calls)
			}
			if got := w.q(`(SELECT string_agg(server||'/'||tool||': '||refusal, ' | ') FROM ao.tool_calls WHERE run_id=$1 AND status='refused' AND tool<>'server/discover')`, w.runID); !strings.Contains(got, c.want) || strings.Contains(got, toolPass) {
				t.Errorf("the run page row says %q", got)
			}
		})
	}
	t.Run("not held", func(t *testing.T) {
		w, mb := memoryWorld(t, "ro")
		w.serve()
		if res, err := callTool(t, w.session("project_memory"), "learn", map[string]any{"text": strings.Repeat("long ", 2000)}); err != nil || res.IsError || len(mb.calls) != 1 {
			t.Errorf("%v %s", err, textOf(res))
		}
	})
}

// PAR-178: the three holds (open web, after research, a card run that was handed a suspect answer) ask one rule of what changes nothing: of a memory server only recall, and only a recall
// the owner classed read.
func TestTheThreeHoldsAgreeOnWhatChangesNothing(t *testing.T) {
	for _, hold := range []struct{ name, flags string }{
		{"open web", `open_egress=true, attended=true`},
		{"after research", `research_marked=true`},
		{"suspect answer", `research_suspect=true`},
	} {
		t.Run(hold.name, func(t *testing.T) {
			w, mb := memoryWorld(t, "rw")
			chatRun(t, w)
			w.exec(t, `UPDATE ao.runs SET `+hold.flags+` WHERE id=$1`, w.runID)
			w.serve()
			through := func(tool string, args map[string]any) bool {
				before := len(mb.calls)
				res, err := callTool(t, w.session("agent_memory"), tool, args)
				if err != nil {
					t.Fatal(err)
				}
				if len(mb.calls) == before && !strings.HasPrefix(textOf(res), "set aside") && !strings.HasPrefix(textOf(res), "proposed") && !strings.Contains(textOf(res), contract.ResearchRefused) {
					t.Errorf("%s: held without saying how: %s", tool, textOf(res))
				}
				return len(mb.calls) > before
			}
			if through("learn", map[string]any{"text": "x"}) || through("retire", map[string]any{"id": "ab12cd34"}) {
				t.Error("a write went through")
			}
			if !through("recall", map[string]any{"query": "x"}) {
				t.Error("recall was held")
			}
			w.exec(t, `UPDATE ao.mcp_tools SET owner_class=false WHERE name='recall'`)
			if through("recall", map[string]any{"query": "x"}) {
				t.Error("a recall the owner never classed went through")
			}
		})
	}
}

// The run that decides memory notes is given one tool and nothing else, whatever its agent reaches otherwise.
func TestADecidingRunIsGrantedDecideNotesAlone(t *testing.T) {
	w, _ := memoryWorld(t, "rw")
	chatID := chatRun(t, w)
	w.exec(t, `UPDATE ao.chats SET decides_notes=true WHERE id=$1`, chatID)
	g := Grant{RunID: w.runID, FactoryTools: []string{"submit_result"}, Files: []FileGrant{{}},
		Servers: []ServerGrant{{Name: "project_memory", Tools: []string{"learn"}}, {Name: deputyToolsServer, Tools: []string{"query_db", "move_card", contract.DecideNotesTool}}}}
	if err := narrowWoken(context.Background(), w.pool, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Servers) != 1 || g.Servers[0].Name != deputyToolsServer || !slices.Equal(g.Servers[0].Tools, []string{contract.DecideNotesTool}) || g.Files != nil || g.FactoryTools != nil {
		t.Errorf("granted %+v, files %v, factory tools %v", g.Servers, g.Files, g.FactoryTools)
	}
}

// A note whose arguments are no object could be neither shown to whoever decides it nor written: it is refused at once, and the run page shows the call.
func TestAHeldNoteWhoseArgumentsAreNoObjectIsRefused(t *testing.T) {
	w, mb := memoryWorld(t, "rw")
	chatID := chatRun(t, w)
	w.exec(t, `UPDATE ao.runs SET research_marked=true WHERE id=$1`, w.runID)
	w.serve()
	s := w.session("agent_memory")
	for _, args := range []any{[]string{"x"}, "x", 7} {
		res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "learn", Arguments: args})
		if err != nil || !res.IsError || !strings.Contains(textOf(res), "not made") {
			t.Errorf("learn %v: %v %s", args, err, textOf(res))
		}
	}
	if got := w.q(`(SELECT count(*) FROM ao.proposals WHERE chat_id=$1)`, chatID); got != "0" {
		t.Errorf("%s notes were stored", got)
	}
	if got := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND status='refused' AND tool='learn')`, w.runID); got != "3" {
		t.Errorf("%s rows on the run page, want 3", got)
	}
	if len(mb.calls) != 0 {
		t.Errorf("memory was reached: %v", mb.calls)
	}
}

// A run started for open alerts (PAR-198) reaches the deputy-owner's own tools and its memory: no other server, no credential file, no factory tool.
func TestAnAlertLookKeepsItsToolsAndItsMemoryAlone(t *testing.T) {
	w, _ := memoryWorld(t, "rw")
	chatID := chatRun(t, w)
	w.exec(t, `UPDATE ao.chats SET looks_at_alerts=true WHERE id=$1`, chatID)
	g := Grant{RunID: w.runID, FactoryTools: []string{"submit_result"}, Files: []FileGrant{{}},
		Servers: []ServerGrant{{Name: "agent_memory"}, {Name: "github"}, {Name: "project_memory"}, {Name: "shared_memory"}, {Name: deputyToolsServer, Tools: []string{"act", "research"}}, {Name: "playwright"}}}
	if err := narrowWoken(context.Background(), w.pool, &g); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range g.Servers {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{"agent_memory", "project_memory", "shared_memory", deputyToolsServer}) || !slices.Equal(g.Servers[3].Tools, []string{"act", "research"}) || g.Files != nil || g.FactoryTools != nil {
		t.Errorf("granted %v, files %v, factory tools %v", g.Servers, g.Files, g.FactoryTools)
	}
}

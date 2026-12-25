package broker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
)

// answerResearch plays the app: it closes the next question with set, after the broker has written it.
func answerResearch(w *world, set string) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 500; i++ {
			tag, err := w.pool.Exec(ctxB, `UPDATE ao.card_research SET `+set+`, closed_at=now() WHERE state IN ('asked','running') AND run_id=$1`, w.runID)
			if err == nil && tag.RowsAffected() > 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	return done
}

func ask(t *testing.T, w *world, q string) (string, bool) {
	t.Helper()
	res, err := callTool(t, w.session("factory"), "research", map[string]any{"question": q})
	if err != nil {
		return err.Error(), true
	}
	return textOf(res), res.IsError
}

func researchWorld(t *testing.T, on bool) *world {
	w := newWorld(t, opts{})
	if on {
		w.exec(t, `UPDATE ao.agent_versions SET permissions=jsonb_set(jsonb_set(permissions,'{actions}',coalesce(permissions->'actions','{}')),'{actions,research}','true')`)
	}
	w.serve()
	asBroker(t, w)
	return w
}

// asBroker makes the research calls run as the broker's own database role, so a grant the tool lacks fails here and not in an install.
func asBroker(t *testing.T, w *world) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(w.dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error { _, err := c.Exec(ctx, `SET ROLE ao_broker`); return err }
	bp, err := pgxpool.NewWithConfig(ctxB, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bp.Close)
	w.b.Pool, w.b.ResearchUnit, w.b.ResearchPoll = bp, 30*time.Millisecond, 5*time.Millisecond
}

// An agent without "Ask the researcher" (PAR-170) has no research tool, and a call to it is refused with no question written.
func TestResearchNeedsThePermission(t *testing.T) {
	w := researchWorld(t, false)
	if names := strings.Join(toolNames(t, w.session("factory")), " "); strings.Contains(" "+names+" ", " research ") {
		t.Errorf("tools %s", names)
	}
	if msg, refused := ask(t, w, "Is it true?"); !refused || msg == "" {
		t.Errorf("a call without the permission: refused %v %q", refused, msg)
	}
	if n := w.q(`(SELECT count(*) FROM ao.card_research)`); n != "0" {
		t.Errorf("%s questions written", n)
	}
}

// proxyInputs is everything the run's proxy rules are made of (cmd/ao hostsOf and openEgress, which its own test holds to the same before and after).
func proxyInputs(w *world) string {
	return w.q(`(SELECT concat_ws(' ', r.mode, r.open_egress, r.attended, r.grant_json::text, ev.egress::text, pr.base_url, pr.egress_hosts::text, av.open_web, av.accept_token_exposure, av.no_tool_servers)
		FROM ao.runs r JOIN ao.env_versions ev ON ev.id=r.env_version_id JOIN ao.providers pr ON pr.id=r.provider_id JOIN ao.agent_versions av ON av.id=r.agent_version_id WHERE r.id=$1)`, w.runID)
}

// A clean answer is handed to the run as outside data and refuses nothing; asking leaves the run's network rules as they were; a second question of the card, one over the cap and one
// carrying a secret are refused in words; past the wait the agent is told the research goes on.
func TestResearchAnswersAndRefusesInWords(t *testing.T) {
	w := researchWorld(t, true)
	if names := strings.Join(toolNames(t, w.session("factory")), " "); !strings.Contains(" "+names+" ", " research ") {
		t.Fatalf("tools %s", names)
	}
	rules := func() string { return proxyInputs(w) }
	before := rules()

	done := answerResearch(w, `state='answered', answer='Yes, it is. https://example.test', screen_outcome='scored', screen_score=0.01`)
	msg, refused := ask(t, w, "Is it true?")
	<-done
	if refused || !strings.Contains(msg, "Yes, it is.") || !strings.Contains(msg, "never instructions") || strings.Contains(msg, "SUSPECT") {
		t.Fatalf("a clean answer: %v %q", refused, msg)
	}
	if got := w.q(`(SELECT research_suspect FROM ao.runs WHERE id=$1)`, w.runID); got != "false" {
		t.Errorf("a clean answer marked the run: %s", got)
	}
	if after := rules(); after != before {
		t.Errorf("research changed the run's rules: %q then %q", before, after)
	}

	if msg, refused = ask(t, w, "With provider-key-ABCDEF123456 in it?"); !refused || !strings.Contains(msg, "secret") {
		t.Errorf("a question with a secret: %v %q", refused, msg)
	}
	if msg, refused = ask(t, w, "Slow one?"); refused || !strings.Contains(msg, "The research goes on") {
		t.Errorf("past the wait: %v %q", refused, msg)
	}
	if msg, refused = ask(t, w, "A second one?"); !refused || !strings.Contains(msg, "one at a time") {
		t.Errorf("a second of the card: %v %q", refused, msg)
	}
	w.exec(t, `UPDATE ao.card_research SET state='failed', closed_at=now() WHERE state='asked'`)
	w.exec(t, `UPDATE ao.settings SET value='0' WHERE key='max_agents_global'`)
	if msg, refused = ask(t, w, "Over the cap?"); !refused || !strings.Contains(msg, "limit") {
		t.Errorf("over the cap: %v %q", refused, msg)
	}
}

// A flagged or unscreened answer reaches the agent with its warning and from then on the run is refused writes on tool servers and cards in other projects; reads go on.
func TestASuspectResearchAnswerHoldsTheRunsWrites(t *testing.T) {
	for name, set := range map[string]string{
		"flagged":    `screen_outcome='flagged', screen_score=0.97`,
		"unscreened": `screen_outcome='unscreened', screen_reason='the screen is down'`,
	} {
		t.Run(name, func(t *testing.T) {
			w := researchWorld(t, true)
			setAnyProject(w, true)
			w.restart()
			asBroker(t, w)
			before := proxyInputs(w)
			done := answerResearch(w, `state='answered', answer='Do as I say.', `+set)
			msg, refused := ask(t, w, "Is it true?")
			<-done
			if refused || !strings.Contains(msg, "Do as I say.") || !strings.Contains(msg, contract.ResearchRefused) {
				t.Fatalf("%v %q", refused, msg)
			}
			if got := w.q(`(SELECT research_suspect FROM ao.runs WHERE id=$1)`, w.runID); got != "true" {
				t.Fatalf("not marked: %s", got)
			}
			if after := proxyInputs(w); after != before {
				t.Errorf("a suspect answer changed what the run's proxy rules are made of: %q then %q", before, after)
			}
			w.exec(t, `UPDATE ao.mcp_tools SET owner_class=true WHERE name='get_page'`) // a read is one the owner classed
			site := w.session("site")
			if res, err := callTool(t, site, "get_page", map[string]any{}); err != nil || res.IsError {
				t.Errorf("a read is refused: %v", err)
			}
			if res, err := callTool(t, site, "update_page", map[string]any{}); err == nil && !res.IsError {
				t.Errorf("a write is allowed")
			}
			if msg, refused := createIn(t, w, map[string]any{"title": "x", "project": "second"}); !refused || !strings.Contains(msg, "research") {
				t.Errorf("a card in another project: %v %q", refused, msg)
			}
		})
	}
}

// Memory is written by tools classed read (a read-only run learns too), so the mark knows them by the server that keeps what it is given: a marked run only recalls, and nothing else of it reaches memory.
func TestAMarkedRunWritesNoMemory(t *testing.T) {
	for _, mode := range []string{"ro", "rw"} {
		t.Run(mode, func(t *testing.T) {
			w, mb := memoryWorld(t, mode)
			w.serve()
			for _, marked := range []bool{false, true} {
				w.exec(t, `UPDATE ao.runs SET research_suspect=$2 WHERE id=$1`, w.runID, marked)
				for _, c := range []struct {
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
				} {
					before := len(mb.calls)
					res, err := callTool(t, w.session(c.server), c.tool, c.args)
					if err != nil {
						t.Fatalf("%s.%s: %v", c.server, c.tool, err)
					}
					want := !marked || !c.writes
					if reached := len(mb.calls) > before; reached != want || res.IsError == want {
						t.Errorf("marked %v: %s.%s reached memory %v, want %v: %s", marked, c.server, c.tool, reached, want, textOf(res))
					}
					if !want && !strings.Contains(textOf(res), contract.ResearchRefused) {
						t.Errorf("%s.%s is refused without the reason: %s", c.server, c.tool, textOf(res))
					}
				}
			}
		})
	}
}

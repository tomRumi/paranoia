package render_test

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
)

// PAR-221: a run with no card is told what /work and /paranoia hold, in ready.md and, on a resumed turn, in delta.md; instructions written before are told where the source is.
func TestARunIsToldWhatItsSourceMountsHold(t *testing.T) {
	ctx, pool := resumedCard(t, "lk", 331)
	exec := func(q string) {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE ao.runs r SET agent_id=a.id, agent_version_id=a.current_version_id FROM ao.agents a WHERE a.name='deputy-owner' AND r.run_key LIKE 'lk-%'`)
	look := &contract.Look{Work: "/r/x/code/demo", Project: "demo", Words: "/work holds the code of the project Demo at commit abcabcabcabc of its base branch.", Paranoia: "/usr/local/lib/paranoia/x", ParanoiaCommit: strings.Repeat("e", 40)}
	said := []string{look.Words + " /work is read-only.", "/paranoia holds Paranoia's own source, the release the app runs (commit eeeeeeeeeeee), read-only."}
	files := func(verb string, l *contract.Look) (string, string, string) {
		f, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "lk-now", Verb: verb, Look: l})
		if err != nil {
			t.Fatal(err)
		}
		return string(f["inbox/ready.md"]), string(f["inbox/delta.md"]), string(f["config/role.md"])
	}
	has := func(what, text string, want ...string) {
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s lacks %q:\n%s", what, w, text)
			}
		}
	}

	// the deputy-owner on a card: its own clone, and Paranoia beside it
	rd, d, _ := files("deliver", &contract.Look{Paranoia: look.Paranoia, ParanoiaCommit: look.ParanoiaCommit})
	has("ready.md of a card run", rd, "/work is your project checkout", said[1])
	has("delta.md of a card run", d, "Since your last wake", said[1])

	exec(`UPDATE ao.runs SET kind='chat', card_id=NULL, project_id=NULL, node_id=NULL, stage_key=NULL, workflow_version_id=NULL, mode='rw',
		chat_id=(SELECT id FROM ao.chats LIMIT 1) WHERE run_key='lk-now'`)
	rd, d, role := files("start", look)
	has("ready.md of a chat", rd, "Mode: read-write. /work is read-only here", said[0], said[1], "/state is yours, survives between your turns and is the place to write")
	if strings.Contains(rd, "your project checkout") || d != "" {
		t.Errorf("a first turn of a chat:\n%s\n%s", rd, d)
	}
	has("role.md", role, "/paranoia")
	rd, d, _ = files("deliver", look)
	has("ready.md of a resumed chat", rd, "Wake: resumed. /inbox/delta.md says what /work holds now.")
	has("delta.md of a resumed chat", d, "# Since your last turn", said[0], said[1])

	exec(`UPDATE ao.agent_versions SET instructions_md='Old words: the source is in /work.' WHERE id=(SELECT agent_version_id FROM ao.runs WHERE run_key='lk-now')`)
	_, _, role = files("start", look)
	has("role.md of edited instructions", role, "Old words: the source is in /work.", "# Where the source is", "this replaces")

	// the architect and the researcher: their /work, never a word of /paranoia
	for agent, l := range map[string]*contract.Look{
		"architect":  {Work: look.Work, Project: "demo", Words: look.Words},
		"researcher": {Work: "/r/x/code/_none", Words: "/work is empty: this agent has open web access, so it gets no project code."},
	} {
		exec(`UPDATE ao.runs r SET agent_id=a.id, agent_version_id=a.current_version_id FROM ao.agents a WHERE a.name='` + agent + `' AND r.run_key='lk-now'`)
		rd, _, _ := files("start", l)
		rd2, d, _ := files("deliver", l)
		has("ready.md of the "+agent, rd, l.Words)
		has("delta.md of the "+agent, d, "# Since your last turn", l.Words)
		for _, text := range []string{rd, rd2, d} {
			if strings.Contains(text, "/paranoia") || strings.Contains(text, "your project checkout") {
				t.Errorf("the %s is told too much:\n%s", agent, text)
			}
		}
	}
}

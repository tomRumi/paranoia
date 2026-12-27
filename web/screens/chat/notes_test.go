package chat

import (
	"context"
	"html/template"
	"strings"
	"testing"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
)

// PAR-245 A6: a note that waits for the screen says so and why, the chat keeps looking for the change, and the reason is gone once it is screened.
func TestANoteBoxSaysItWaitsForTheScreen(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var chat, id int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, id FROM ao.agents WHERE name='deputy-owner' RETURNING id`).Scan(&chat); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "note-box", "rw", "", 972)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO ao.proposals(chat_id, run_id, source, name, tool, args, kind, status, waiting) VALUES ($1,$2,'toolserver','agent_memory','learn','{"text":"x"}','note','queued','the scorer did not answer') RETURNING id`, chat, run).Scan(&id); err != nil {
		t.Fatal(err)
	}
	c := &C{Env: core.Env{DB: pool}}
	box := func() (string, bool) {
		t.Helper()
		out, moving := c.notesVM(ctx, chat)
		if len(out) != 1 {
			t.Fatalf("%d boxes", len(out))
		}
		return out[0].State, moving
	}
	if state, moving := box(); state != "waiting for the screen: the scorer did not answer" || !moving {
		t.Errorf("%q, polled %v", state, moving)
	}
	html := func() string {
		t.Helper()
		out, _ := c.notesVM(ctx, chat)
		var b strings.Builder
		if err := template.Must(template.New("").Funcs(core.Funcs()).Parse(proposalTplText)).ExecuteTemplate(&b, "notes", map[string]any{"X": "", "Notes": out}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if got := html(); !strings.Contains(got, "nothing for you to do: waiting for the screen") {
		t.Errorf("an outage: %s", got)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.proposals SET waiting='no scoring provider is chosen: the owner has to choose one or switch the screen off' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if got := html(); strings.Contains(got, "nothing for you to do") || !strings.Contains(got, "set aside: waiting for the screen: no scoring provider") {
		t.Errorf("no provider: %s", got)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.proposals SET screen='clean', waiting='' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if state, _ := box(); state != "clef and the deputy-owner decide" {
		t.Errorf("screened: %q", state)
	}
}

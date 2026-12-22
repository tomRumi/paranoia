package chat_test

import (
	"context"
	"strings"
	"testing"
)

// Slice 10C, research marking per session: once a chat has received a research answer, every later turn of that chat is research-marked from its start (before its first tool call), until
// New session, whose chat starts unmarked. A turn of the same chat that asked nothing is marked too: the answer is in its session.
func TestEveryLaterTurnOfAResearchedChatIsMarkedUntilNewSession(t *testing.T) {
	ctx := context.Background()
	x := newResearchSite(t)
	chatID, first := x.chatWithRun("k1")
	marked := func(id int64) (m bool) {
		x.pool.QueryRow(ctx, `SELECT research_marked FROM ao.runs WHERE id=$1`, id).Scan(&m)
		return
	}
	if marked(first) {
		t.Fatal("a turn with no research is marked")
	}
	x.ask(first, "Look it up.")
	x.cs.Send(ctx, chatID, x.owner, "k2", "Now set the project up.")
	x.cs.Wait()
	var second int64
	x.pool.QueryRow(ctx, `SELECT max(id) FROM ao.runs WHERE chat_id=$1`, chatID).Scan(&second)
	if second == first || !marked(second) {
		t.Fatalf("the next turn of a researched chat (R-%d) is not marked", second)
	}
	x.cs.Send(ctx, chatID, x.owner, "k3", "And again.")
	x.cs.Wait()
	var third int64
	x.pool.QueryRow(ctx, `SELECT max(id) FROM ao.runs WHERE chat_id=$1`, chatID).Scan(&third)
	if !marked(third) {
		t.Fatal("a later turn lost the mark")
	}
	fresh, run := x.chatWithRun("k4") // New session
	if fresh == chatID || marked(run) {
		t.Fatalf("the new session's first turn is marked (chat %d)", fresh)
	}
}

// A research call that brings no answer still gives the deputy-owner the run's reason, which the research run wrote: the turn is marked as for an answer, and so is every later turn of its
// chat.
func TestAResearchFailureToldToTheDeputyOwnerMarksTheTurnAndTheSession(t *testing.T) {
	ctx := context.Background()
	x := newResearchSite(t)
	chatID, first := x.chatWithRun("k1")
	marked := func(id int64) (m bool) {
		x.pool.QueryRow(ctx, `SELECT research_marked FROM ao.runs WHERE id=$1`, id).Scan(&m)
		return
	}
	x.f.answer = ""
	if _, err := x.rs.Ask(ctx, first, "Look it up."); err == nil || !strings.Contains(err.Error(), "no answer from the researcher") {
		t.Fatalf("a researcher with no answer: %v", err)
	}
	if !marked(first) {
		t.Error("the turn told the research run's failure is not marked")
	}
	x.cs.Send(ctx, chatID, x.owner, "k2", "Now set the project up.")
	x.cs.Wait()
	var second int64
	x.pool.QueryRow(ctx, `SELECT max(id) FROM ao.runs WHERE chat_id=$1`, chatID).Scan(&second)
	if second == first || !marked(second) {
		t.Errorf("the next turn of a chat told a research failure (R-%d) is not marked", second)
	}
}

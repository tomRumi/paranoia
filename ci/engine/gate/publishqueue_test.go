package gate

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/store/dbtest"
)

// PAR-132: a code project publishes one card at a time, and a merge refused because main moved is never a failure of the card. n16 is Publish.

// twoApproved is two cards of a code project at the owner's gate, ready to be approved.
func twoApproved(t *testing.T) (*World, *fakes.CodeHost, int64, int64) {
	t.Helper()
	w := NewWorld(t, Options{WipLimit: 4, MaxAgents: 4})
	host := &fakes.CodeHost{CI: "success"}
	w.CN.Code = host
	return w, host, atTheGate(t, w, "first"), atTheGate(t, w, "second")
}

func approve(t *testing.T, w *World, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		if err := w.ApproveGate(id); err != nil {
			t.Fatal(err)
		}
		w.Drain()
	}
}

func (w *World) merged(id int64) bool { return w.CN.Merged(cardKeyOf(w, id)) }

// A1, A2: the second card says which card it waits for and asks the code host nothing; it goes on by itself once the first is published.
func TestApprovedCardsArePublishedOneAfterTheOther(t *testing.T) {
	w, host, a, b := twoApproved(t)
	host.CI = "pending"
	before := w.CN.Updates()
	approve(t, w, a, b)
	look(w, a)
	look(w, b)
	if v, want := w.View(b), "Waiting for "+cardKeyOf(w, a)+" to be published"; v.Detail != want || v.State != "ready" {
		t.Fatalf("the second card: %+v, want %q", v, want)
	}
	if v := w.View(a); !strings.Contains(v.Detail, "Waiting for the checks") || w.CN.Updates() != before+1 {
		t.Fatalf("the first card: %+v, updates %d", v, w.CN.Updates()-before)
	}
	host.CI = "success"
	look(w, a) // only the first is looked at: its leaving wakes the second
	if !w.merged(a) || !w.merged(b) || w.CN.Updates() != before+2 || w.asked(b) != 0 {
		t.Fatalf("merged %v %v, updates %d: %+v", w.merged(a), w.merged(b), w.CN.Updates()-before, w.View(b))
	}
}

// A3
func TestAConflictAtPublishGoesBackAndTheNextCardGoesOn(t *testing.T) {
	w, host, a, b := twoApproved(t)
	host.Conflict, host.ConflictCard = []string{"a.go", "docs/b.md"}, cardKeyOf(w, a)
	approve(t, w, a, b)
	look(w, b)
	body := w.Str(`SELECT body FROM ao.evidence WHERE card_id=$1 AND kind='ci_run' AND title LIKE 'Conflict with main: %'`, a)
	if v := w.View(a); v.Node != "n8" || v.State == "blocked" || !strings.Contains(body, "a.go\ndocs/b.md") || !w.merged(b) {
		t.Fatalf("the conflicting card: %+v\n%s\nsecond merged %v: %+v", v, body, w.merged(b), w.View(b))
	}
}

// A4, A5: whatever else the host is doing at the time, a moved base only brings the branch up to date again; the history says to which commit of main, once.
func TestAMovedBaseIsNeverAFailureOfTheCard(t *testing.T) {
	dbtest.Parallel(t)
	for name, meanwhile := range map[string]func(*fakes.CodeHost){
		"the same head":   func(*fakes.CodeHost) {},
		"a new head":      func(h *fakes.CodeHost) { h.Moved = "head-after-the-update" },
		"a silent host":   func(h *fakes.CodeHost) { h.Silent = true },
		"no head to push": func(h *fakes.CodeHost) { h.NoWork = true },
	} {
		t.Run(name, func(t *testing.T) {
			w := NewWorld(t, Options{})
			host := &fakes.CodeHost{CI: "success"}
			w.CN.Code = host
			id := atTheGate(t, w, "moved base")
			host.BaseMoves, host.Base = 3, "0123456789abcdef"
			approve(t, w, id)
			meanwhile(host)
			for range 2 {
				look(w, id)
				if v := w.View(id); v.State == "blocked" || v.Attempts != 0 || v.Node != "n16" || w.asked(id) != 0 {
					t.Fatalf("while main moves: %+v", v)
				}
			}
			host.Silent, host.NoWork = false, false
			for range 3 {
				look(w, id)
			}
			if v := w.View(id); !w.merged(id) || v.State == "blocked" {
				t.Fatalf("after main stood still: %+v", v)
			}
			heads := map[bool]int{true: 2, false: 1}[name == "a new head"]
			if n := w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='connector.updated' AND summary LIKE 'main at 0123456789ab was brought%'`, id); n != heads {
				t.Fatalf("history rows of the update: %d, want %d", n, heads)
			}
		})
	}
}

func TestTheChecksStepSaysWhichCommitOfMainItBroughtIn(t *testing.T) {
	w, host, id := ciWorld(t, Options{})
	host.Base = "0123456789abcdef"
	implement(t, w, id)
	words := w.Str(`SELECT summary FROM ao.history WHERE card_id=$1 AND action='connector.updated'`, id)
	if !strings.HasPrefix(words, "main at 0123456789ab was brought into the card's branch, which is now at head-") {
		t.Fatalf("history: %q", words)
	}
}

// PAR-243 A6: the history names each numbered file the update renamed, old and new, and why; without a rename the words are as before (the test above).
func TestTheHistoryNamesTheNumberedFilesTheUpdateRenamed(t *testing.T) {
	w, host, id := ciWorld(t, Options{})
	host.Base = "0123456789abcdef"
	host.Renamed = [][2]string{{"migrations/0771_a.sql", "migrations/0772_a.sql"}, {"migrations/0772_b.sql", "migrations/0773_b.sql"}}
	implement(t, w, id)
	words := w.Str(`SELECT summary FROM ao.history WHERE card_id=$1 AND action='connector.updated'`, id)
	for _, want := range []string{"migrations/0771_a.sql is now migrations/0772_a.sql", "migrations/0772_b.sql is now migrations/0773_b.sql", "because main already holds that number or a higher one"} {
		if !strings.Contains(words, want) {
			t.Fatalf("history lacks %q: %q", want, words)
		}
	}
}

// PAR-243: a number that cannot be given for certain sends the card back as a conflict does, with the reason in words, not as a conflict in files.
func TestANumberThatCannotBeGivenSendsTheCardBackWithTheReason(t *testing.T) {
	w, host, a, b := twoApproved(t)
	host.Unnumbered, host.ConflictCard = "two new files in migrations have the number 771", ""
	approve(t, w, a)
	look(w, a)
	body := w.Str(`SELECT body FROM ao.evidence WHERE card_id=$1 AND kind='ci_run' AND title='Conflict with main: a new numbered file needs a new number'`, a)
	history := w.Str(`SELECT summary FROM ao.history WHERE card_id=$1 AND action='connector.sent_back'`, a)
	if v := w.View(a); v.Node != "n8" || v.State == "blocked" || !strings.Contains(body, host.Unnumbered) || !strings.Contains(history, host.Unnumbered) || w.merged(a) {
		t.Fatalf("the card: %+v\n%s\n%s (second %v)", v, body, history, w.merged(b))
	}
}

// A card that waits for a person is not in the queue.
func TestACardWaitingForAPersonGivesUpItsTurn(t *testing.T) {
	dbtest.Parallel(t)
	t.Run("a fence path", func(t *testing.T) {
		w, host, a, b := twoApproved(t)
		host.FenceCard = cardKeyOf(w, a)
		approve(t, w, a, b)
		if v := w.View(a); !strings.Contains(v.Detail, "Waiting for the owner to merge") || w.merged(a) || !w.merged(b) {
			t.Fatalf("first %+v, second merged %v: %+v", v, w.merged(b), w.View(b))
		}
		host.BaseMoves = 1 // the second card's merge moved main under it
		look(w, a)
		if v := w.View(a); v.State == "blocked" || !strings.Contains(v.Detail, "main moved on") {
			t.Fatalf("after main moved: %+v", v)
		}
		look(w, a)
		if v := w.View(a); !strings.Contains(v.Detail, "Waiting for the owner to merge") {
			t.Fatalf("after the update: %+v", v)
		}
	})
	t.Run("a cancelled check", func(t *testing.T) {
		w, host, a, b := twoApproved(t)
		host.CI = "cancelled"
		approve(t, w, a)
		host.CI = "pending"
		approve(t, w, b)
		if v := w.View(b); !strings.Contains(v.Detail, "Waiting for the checks") {
			t.Fatalf("the second card: %+v", v)
		}
	})
}

// Only a card live at Publish holds the turn: a Blocked or hand-moved one leaves its effect `started` and must hold nobody up.
func TestACardThatLeftPublishHoldsNobodyUp(t *testing.T) {
	dbtest.Parallel(t)
	t.Run("moved by hand", func(t *testing.T) {
		w, host, a, b := twoApproved(t)
		host.CI = "pending"
		approve(t, w, a, b)
		if err := w.Move(a, "backlog"); err != nil {
			t.Fatal(err)
		}
		host.CI = "success"
		look(w, b)
		if !w.merged(b) {
			t.Fatalf("the second card: %+v", w.View(b))
		}
	})
	t.Run("blocked, then back", func(t *testing.T) {
		w, host, a, b := twoApproved(t)
		host.CI = "pending"
		approve(t, w, a, b)
		w.X(`UPDATE ao.cards SET state='blocked', due_at=NULL WHERE id=$1`, a)
		look(w, b)
		if v := w.View(b); !strings.Contains(v.Detail, "Waiting for the checks") {
			t.Fatalf("the second card while the first is blocked: %+v", v)
		}
		w.X(`UPDATE ao.cards SET state='ready' WHERE id=$1`, a)
		look(w, a)
		if v, want := w.View(a), "Waiting for "+cardKeyOf(w, b)+" to be published"; v.Detail != want {
			t.Fatalf("the returned card: %+v, want %q", v, want)
		}
	})
}

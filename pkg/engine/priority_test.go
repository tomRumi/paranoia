package engine_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// claimHold holds the worker that claimed one of the named cards until release says so: the other workers look at the other waiting cards while the higher-priority card has not
// taken its place yet. Without that, the order of the claim alone would decide and a test could not tell whether the place itself is checked.
type claimHold struct {
	mu      sync.Mutex
	cards   map[int64]bool
	release func() bool
	log     []int64 // every claim, in order
}

// claimsOf: which of the cards were claimed, in the order of the claims, from now on.
func (h *claimHold) claimsOf(ids ...int64) []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(h.log), func(c int64) bool { return !slices.Contains(ids, c) })
}

func (h *claimHold) forget() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log = nil
}

func (h *claimHold) claimed(ctx context.Context, card int64) {
	h.mu.Lock()
	h.log = append(h.log, card)
	held, release := h.cards[card], h.release
	delete(h.cards, card)
	h.mu.Unlock()
	if !held {
		return
	}
	for end := time.Now().Add(8 * time.Second); !release() && time.Now().Before(end) && ctx.Err() == nil; {
		time.Sleep(20 * time.Millisecond)
	}
}

func (h *claimHold) arm(release func() bool, cards ...int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.release, h.cards = release, map[int64]bool{}
	for _, c := range cards {
		h.cards[c] = true
	}
}

// priorityRig: the named cards of the demo builds run for an hour (they hold their slot until the test moves them away), every other run is short; limits are the given SQL.
func priorityRig(t *testing.T, cfg engine.Config, maxAgents, wip int) (*rig, *claimHold, func(project, title, priority string) int64) {
	t.Helper()
	h := &claimHold{}
	cfg.Hooks = &engine.Hooks{Claimed: h.claimed}
	r := newRig(t, cfg)
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 100 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	if _, err := r.pool.Exec(r.ctx, fmt.Sprintf(`UPDATE ao.projects SET max_agents=10, wip_limit=%d; UPDATE ao.settings SET value='%d' WHERE key='max_agents_global'`, wip, maxAgents)); err != nil {
		t.Fatal(err)
	}
	return r, h, func(project, title, priority string) int64 {
		id := r.card(project, title)
		if _, err := r.pool.Exec(r.ctx, `UPDATE ao.cards SET priority=$2 WHERE id=$1`, id, priority); err != nil {
			t.Fatal(err)
		}
		return id
	}
}

// start moves a card to Build and waits until the engine says it waits in that state: the order of the calls is the order of waiting.
func (r *rig) start(card int64, want string) {
	r.t.Helper()
	if err := r.move(card, "build"); err != nil {
		r.t.Fatal(err)
	}
	r.waitState(card, want, 10*time.Second)
}

func (r *rig) park(card int64) {
	r.t.Helper()
	if err := r.move(card, "backlog"); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) runs(card int64) int {
	return r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, card)
}

// firstRuns: the cards of ids in the order their first run was written.
func (r *rig) firstRuns(ids ...int64) []int64 {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `SELECT card_id FROM ao.runs WHERE card_id = ANY($1) GROUP BY card_id ORDER BY min(id)`, ids)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var got []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			r.t.Fatal(err)
		}
		got = append(got, id)
	}
	return got
}

// longRuns makes the runs of the given cards last until they are moved away.
func (r *rig) longRuns(cards ...int64) {
	short := r.fl.Script
	uids := map[string]bool{}
	for _, c := range cards {
		var uid string
		if err := r.pool.QueryRow(r.ctx, `SELECT uid::text FROM ao.cards WHERE id=$1`, c).Scan(&uid); err != nil {
			r.t.Fatal(err)
		}
		uids[uid] = true
	}
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		for uid := range uids {
			if strings.Contains(s.RunKey, uid) {
				return fakes.Behaviour{After: time.Hour}
			}
		}
		return short(s)
	}
}

func (r *rig) running(card int64) {
	r.t.Helper()
	r.waitFor("the run of the card that holds the slot", 10*time.Second, func() bool {
		return r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='running'`, card) == 1
	})
}

func (r *rig) lookedAt(card int64, words string) func() bool {
	return func() bool {
		var detail string
		r.pool.QueryRow(context.Background(), `SELECT state_detail FROM ao.cards WHERE id=$1`, card).Scan(&detail)
		var runs int
		r.pool.QueryRow(context.Background(), `SELECT count(*) FROM ao.runs WHERE card_id=$1`, card).Scan(&runs)
		return runs > 0 || strings.Contains(detail, words)
	}
}

// One free agent slot: the high card starts before the normal card that has waited longer, also while the worker that has the high card is slow.
func TestAHigherPriorityTakesTheFreeAgentSlot(t *testing.T) {
	r, hold, card := priorityRig(t, engine.Config{}, 1, 100)
	blocker, older, high := card("demo", "blocker", "normal"), card("demo", "older", "normal"), card("demo", "urgent", "high")
	r.longRuns(blocker)
	r.move(blocker, "build")
	r.running(blocker)
	r.start(older, "waiting_slot")
	r.start(high, "waiting_slot")
	hold.arm(r.lookedAt(older, "higher-priority"), high)
	r.park(blocker)
	r.waitState(high, "waiting_gate", 15*time.Second)
	r.waitState(older, "waiting_gate", 15*time.Second)
	if got, want := r.firstRuns(older, high), []int64{high, older}; !slices.Equal(got, want) {
		t.Fatalf("started in the order %v, want %v (high first)", got, want)
	}
}

// The claim itself takes the higher priority first, so a single worker looks at the high card before the normal card that has waited longer.
func TestTheClaimTakesTheHigherPriorityFirst(t *testing.T) {
	r, hold, card := priorityRig(t, engine.Config{Workers: 1}, 1, 100)
	blocker, older, high := card("demo", "blocker", "normal"), card("demo", "older", "normal"), card("demo", "urgent", "high")
	r.longRuns(blocker)
	r.move(blocker, "build")
	r.running(blocker)
	r.start(older, "waiting_slot")
	r.start(high, "waiting_slot")
	hold.forget()
	r.park(blocker)
	r.waitState(high, "waiting_gate", 15*time.Second)
	r.waitState(older, "waiting_gate", 15*time.Second)
	if got := hold.claimsOf(older, high); len(got) == 0 || got[0] != high {
		t.Fatalf("claimed in the order %v, want %d (high) first", got, high)
	}
}

// Equal priority starts in the order of waiting. One worker: among equals the claim alone decides.
func TestEqualPriorityStartsInWaitingOrder(t *testing.T) {
	r, _, card := priorityRig(t, engine.Config{Workers: 1}, 1, 100)
	blocker := card("demo", "blocker", "normal")
	ids := []int64{card("demo", "one", "normal"), card("demo", "two", "normal"), card("demo", "three", "normal")}
	r.longRuns(blocker)
	r.move(blocker, "build")
	r.running(blocker)
	waiting := []int64{ids[1], ids[2], ids[0]} // the order of waiting, not of numbers
	for _, id := range waiting {
		r.start(id, "waiting_slot")
	}
	r.park(blocker)
	for _, id := range ids {
		r.waitState(id, "waiting_gate", 20*time.Second)
	}
	if got := r.firstRuns(ids...); !slices.Equal(got, waiting) {
		t.Fatalf("started in the order %v, want the waiting order %v", got, waiting)
	}
}

// One stage place: it goes to the high card, not to the normal card that has waited longer.
func TestAHigherPriorityTakesTheFreeStagePlace(t *testing.T) {
	r, hold, card := priorityRig(t, engine.Config{}, 10, 1)
	holder, older, high := card("demo", "holder", "normal"), card("demo", "older", "normal"), card("demo", "urgent", "high")
	r.longRuns(holder, high)
	r.move(holder, "build")
	r.running(holder)
	r.start(older, "waiting_wip")
	r.start(high, "waiting_wip")
	hold.arm(r.lookedAt(older, "higher-priority card goes first for the Build slot"), high)
	r.park(holder)
	r.running(high)
	if v := r.view(older); v.State != "waiting_wip" || r.runs(older) != 0 {
		t.Fatalf("the normal card must wait for the place the high card holds: %+v, %d runs", v, r.runs(older))
	}
}

// A high card that waits because its project is at its own agent limit keeps no slot of the box: a normal card of another project takes it.
func TestAProjectAtItsLimitKeepsNoSlot(t *testing.T) {
	r, _, card := priorityRig(t, engine.Config{}, 2, 100)
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET max_agents=1 WHERE slug='demo'`)
	blocker, high, other := card("demo", "blocker", "normal"), card("demo", "urgent", "high"), card("second", "other", "normal")
	r.longRuns(blocker)
	r.move(blocker, "build")
	r.running(blocker)
	r.start(high, "waiting_slot")
	r.move(other, "build")
	r.waitState(other, "waiting_gate", 15*time.Second)
	if v := r.view(high); v.State != "waiting_slot" {
		t.Fatalf("the high card waits for its own project: %+v", v)
	}
}

// Two high cards of a project with one free place of its own keep one slot of the box, not two.
func TestAProjectKeepsNoMoreSlotsThanItHasPlaces(t *testing.T) {
	r, hold, card := priorityRig(t, engine.Config{}, 2, 100)
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET max_agents=1 WHERE slug='demo'`)
	b1, b2 := card("second", "blocker one", "normal"), card("second", "blocker two", "normal")
	h1, h2, other := card("demo", "urgent one", "high"), card("demo", "urgent two", "high"), card("second", "other", "normal")
	r.longRuns(b1, b2)
	for _, b := range []int64{b1, b2} {
		r.move(b, "build")
		r.running(b)
	}
	r.start(h1, "waiting_slot")
	r.start(h2, "waiting_slot")
	r.start(other, "waiting_slot")
	hold.arm(func() bool { // no rig helper here: a held worker may outlive the test
		var runs int
		r.pool.QueryRow(context.Background(), `SELECT count(*) FROM ao.runs WHERE card_id=$1`, other).Scan(&runs)
		return runs > 0
	}, h1, h2)
	r.park(b1)
	r.park(b2)
	r.waitFor("the normal card of the other project to start while the high cards are held", 5*time.Second, func() bool { return r.runs(other) > 0 })
}

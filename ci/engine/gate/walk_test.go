package gate

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agent_orchestrator/pkg/store/dbtest"
)

// EG3: model-based random walks on the real six-stage graph. Every failure prints the seed and the command that replays it. Each episode is a fresh database and a fresh
// model; an episode's seed is derived from the base seed and the episode number, so `WALK_SEED=<base> WALK_FROM=<n> WALK_EPISODES=1` replays exactly that episode.
//
// Deterministic given the seed: the engine is driven one tick at a time (engine.Tick), time is the test's own clock (World.Advance), the container fates are the walk's.
// Not deterministic: nothing in the walk itself; Postgres row order for equal timestamps is the one thing it leans on and it never mattered in practice.

func envInt(k string, d int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return d
}

func episodeSeed(base int64, ep int) int64 { return base*1000003 + int64(ep) }

// timeMargin is what a walk keeps of its -timeout to end in its own words, before Go's panic.
const timeMargin = 30 * time.Second

// runEpisode executes a list of actions (or generates them) and returns the first difference with the action list that led to it.
// A generating run stops short of the test's deadline: fewer actions than steps and no difference. A replay (the shrinking) never does.
func runEpisode(t *testing.T, seed int64, steps int, replay []Action, cov *Coverage) (diff string, actions []Action, log []string) {
	g, _, err := LoadRules()
	if err != nil {
		t.Fatal(err)
	}
	w := NewWorld(t, Options{WipLimit: 2, MaxAgents: 3, Rounds: 2})
	defer w.Close()
	k := NewWalker(w, g, cov, 2, 3, 2)
	r := rand.New(rand.NewSource(seed))
	n := steps
	end, limited := t.Deadline()
	if replay != nil {
		n = len(replay)
	}
	for i := 0; i < n; i++ {
		var a Action
		if replay != nil {
			a = replay[i]
		} else {
			if limited && time.Until(end) < timeMargin {
				break
			}
			a = Gen(r, k)
		}
		actions = append(actions, a)
		if d := k.Do(a); d != "" {
			cov.fromModel(k.M)
			return fmt.Sprintf("step %d: %s\n   after %s", i+1, d, a), actions, k.Log
		}
	}
	cov.fromModel(k.M)
	return "", actions, k.Log
}

// shrink removes actions while the episode still fails (a simple chunked reduction). It is cheap enough for the lengths the walk produces.
func shrink(t *testing.T, seed int64, fail []Action) []Action {
	cur := fail
	for chunk := len(cur) / 2; chunk >= 1; chunk /= 2 {
		for i := 0; i+chunk <= len(cur); {
			cand := append(append([]Action(nil), cur[:i]...), cur[i+chunk:]...)
			d, _, _ := runEpisode(t, seed, len(cand), cand, NewCoverage())
			if d != "" {
				cur = cand
			} else {
				i += chunk
			}
		}
	}
	return cur
}

// TestWalk runs its episodes beside each other. Only the first one that finds a difference shrinks it, and those not yet started then return. An episode that stops for lack of time
// does not fail by itself: TestWalk says it once, so that ci/engine/judge.py, which drops that one FAIL line, does not read a slow run as a caught mutant.
func TestWalk(t *testing.T) {
	dbtest.Parallel(t)
	steps := envInt("WALK_STEPS", 3000)
	per := envInt("WALK_EPISODE_STEPS", 1000)
	base := int64(envInt("WALK_SEED", 1))
	from := envInt("WALK_FROM", 0)
	episodes := (steps + per - 1) / per
	if v := envInt("WALK_EPISODES", 0); v > 0 {
		episodes = v
	}
	g, _, err := LoadRules()
	if err != nil {
		t.Fatal(err)
	}
	cov := NewCoverage()
	start := time.Now()
	var mu sync.Mutex
	var failed, short atomic.Bool
	episode := func(t *testing.T, ep int) {
		if failed.Load() {
			return
		}
		seed := episodeSeed(base, ep)
		c := NewCoverage()
		d, actions, log := runEpisode(t, seed, per, nil, c)
		mu.Lock()
		cov.Add(c)
		mu.Unlock()
		if d == "" {
			if len(actions) < per {
				short.Store(true)
			}
			return
		}
		first := failed.CompareAndSwap(false, true)
		fmt.Fprintf(os.Stderr, "WALK FAILED in episode %d (seed %d, base %d):\n   %s\n   the last actions:\n      %s\n", ep, seed, base, d, strings.Join(log[max(0, len(log)-16):], "\n      ")) // at once: the shrinking below can take long
		t.Errorf("WALK FAILED in episode %d (seed %d, base %d):\n   %s", ep, seed, base, d)
		if !first || os.Getenv("WALK_NOSHRINK") != "" {
			return
		}
		small := shrink(t, seed, actions)
		var b strings.Builder
		for i, a := range small {
			fmt.Fprintf(&b, "      %d. %s\n", i+1, a)
		}
		dd, _, _ := runEpisode(t, seed, len(small), small, NewCoverage())
		t.Errorf("shrunk from %d to %d actions; the shortest failing list is:\n%s   which fails with: %s\nREPLAY: WALK_SEED=%d WALK_FROM=%d WALK_EPISODES=1 WALK_EPISODE_STEPS=%d ci/run.sh EG   (or ops/gt.sh ./ci/engine/gate -run TestWalk -v)",
			len(actions), len(small), b.String(), dd, base, ep, per)
	}
	t.Run("episodes", func(t *testing.T) {
		for ep := from; ep < from+episodes; ep++ {
			t.Run(strconv.Itoa(ep), func(t *testing.T) {
				t.Parallel()
				episode(t, ep)
			})
		}
	})
	if short.Load() && !failed.Load() { // a slow or busy server: said as what it is, never as a fault of the engine
		t.Errorf("TestWalk ran out of time after %d of %d steps, nothing wrong found up to here (a longer -timeout lets it finish)", cov.Steps, episodes*per)
	}
	t.Logf("%s", cov.Report(g))
	t.Logf("WALK: %d steps in %d episodes of up to %d, %s", cov.Steps, episodes, per, time.Since(start).Round(time.Second))
}

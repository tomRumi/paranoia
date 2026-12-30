package engine

// What the engine is given and how it is set: the narrow interfaces of the things around it (design 4.10), the Deps that carry them, the Config with its defaults, and the test hooks.
// Everything here is read by the engine and written by nobody inside it.

import (
	"cmp"
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/store"
)

// Launcher is what the engine needs to run containers. Start must be safe to call for a name that exists (the engine checks first).
type Launcher interface {
	Prepare(ctx context.Context, s contract.WakeSpec) (contract.WakeSpec, error)
	Start(ctx context.Context, s contract.WakeSpec) error
	// Resume starts a container that exists and was never started (created). It is safe to repeat and safe to race with the start that made it: starting a container that is
	// already starting or running does nothing, so a run is never started twice.
	Resume(ctx context.Context, name string) error
	Inspect(ctx context.Context, name string) (contract.ContainerState, error)
	Stop(ctx context.Context, name string, grace time.Duration) error
	Remove(ctx context.Context, name string) error
	// TakeWorkBack reads what an rw run committed in its /work back into the project's repository. The engine asks it once a run's container has exited, before the card moves on: nil means
	// the work is in the repository, or there was none to take (a read-only run, a project with no repository); an error means it is not, and the card is Blocked in words.
	TakeWorkBack(ctx context.Context, name string) error
	Inventory(ctx context.Context) ([]contract.ContainerInfo, error)
}

// Connector calls the project's connector (restore point, publish, effect_check). The engine blocks with words when none is wired.
type Connector interface {
	Call(ctx context.Context, project, verb string, in any) ([]byte, error)
}

// Branches brings main into the card's branch of a project whose repository is on the code host, before its CI is read (pkg/gitsync). head is "" when the branch holds nothing
// beyond main; base is the commit of main the update
// merged in, "" when the branch had all of main already; renamed is each numbered file that merge gave a new number, old name and new. An error with ConflictFiles() names the files, one with
// Unnumbered() says why a number could not be given, and one with Diverged() needs a person.
// Head is the branch's head ("" when it holds nothing beyond main). Unseen lists the commits of head that a run that was given seen did not see, clean merges of main not counted.
// Compare finds the files git cannot merge between the places of the first card and those of the others. HandMerge says whether only merges of main came after seen, and gives what was
// settled by hand in them; merged is false whenever that cannot be shown.
type Branches interface {
	Compare(ctx context.Context, project string, cards []contract.CardPlaces) (contract.Comparison, error)
	HandMerge(ctx context.Context, project, head, seen string) (hand string, merged bool, err error)
	Update(ctx context.Context, project, cardKey string) (head, base string, renamed [][2]string, err error)
	Head(ctx context.Context, project, cardKey string) (string, error)
	Unseen(ctx context.Context, project, head, seen string) ([]contract.Commit, error)
}

// Evidence checks a gate's required evidence (design 4.4) and returns what is missing, in words. approver is the run the reviewer's own entries are judged by: the approver's review
// run, or the run an agent gate consumes; 0 while there is none (those entries are not judged yet). Everything else is judged by the card's current placement.
type Evidence interface {
	Check(ctx context.Context, tx pgx.Tx, card int64, gate *graph.Node, approver int64) (missing []string, err error)
	// CheckRuns is Check with every entry judged by these runs alone: what one check of a Checks step attached in its round, on its commit.
	CheckRuns(ctx context.Context, tx pgx.Tx, card int64, gate *graph.Node, runs []int64) (missing []string, err error)
	// NoRepository says what the product's newest record of the card's branch says: that the project keeps no repository. known is false while there is no record.
	NoRepository(ctx context.Context, tx pgx.Tx, card int64) (none, known bool, err error)
}

// Notify writes the rows that tell people: Inbox items, Decisions, alerts. All take the engine's transaction,
// so a transition that rolls back leaves no inbox row behind.
type Notify interface {
	Inbox(ctx context.Context, tx pgx.Tx, it contract.InboxItem) (int64, error)
	Decision(ctx context.Context, tx pgx.Tx, d contract.DecisionRec) (int64, error)
	Alert(ctx context.Context, tx pgx.Tx, a contract.Alert) error
	ResolveInbox(ctx context.Context, tx pgx.Tx, key, answer string) error
}

// Readiness proves a run ready before its container starts (design 10.1): the host side and the harness's `ready` verb. A finding is a ready.Problem with a class: an environment
// problem makes the card wait and ask again, a configuration problem Blocks it with the words.
type Readiness interface {
	Ready(ctx context.Context, s contract.WakeSpec) (ready.Report, error)
}

// Deps are the things the engine needs from the rest of the product; every one is faked in tests.
type Deps struct {
	Launcher  Launcher
	Connector Connector // may be nil
	Branches  Branches  // may be nil: no project keeps its work in git, so there is no CI to wait for before a review
	Evidence  Evidence
	Notify    Notify
	Redact    store.Redactor      // may be nil (an instance without a broker): takes the run's own secrets out of what the harness says it received
	Mask      func([]byte) []byte // masks secret shapes in an agent's text before it is quoted; nil: nothing is quoted
	Ready     Readiness           // may be nil: no readiness check (the slice-1 runner has no broker, no provider and no proxy to prove)
	// Sweep is the app's cleanup (owner rule 2026-11-23: a card is Done only when what it made is gone; cmd/ao cleaner). card is "" for everything (every SweepEvery) or the uid of a card that
	// has just reached Done. May be nil: nothing is swept.
	Sweep func(ctx context.Context, card string)
}

// Config holds the engine's numbers. Zero values take the defaults from the design.
type Config struct {
	Workers           int           // goroutines in the pool (G4), default 4
	Safety            time.Duration // safety poll; NOTIFY wakes earlier, default 5 s
	TxTimeout         time.Duration // bound of one transition (G4), default 15 s
	MaxAttempts       int           // G1, default 3
	RunPoll           time.Duration // how often a running container is looked at, default 1 s
	TimeoutUnit       time.Duration // the unit of the no-progress limit (setting no_progress_minutes); default a minute (tests use a second)
	JanitorEvery      time.Duration // default 30 s
	SweepEvery        time.Duration // how often Deps.Sweep runs for everything, default 10 min
	ReadyBound        time.Duration // how long a run's readiness call (prepare, then the harness's ready verb in a short container) may take, default 5 min: the first on a fresh install starts a cold image and asks the provider, which one transition's bound (TxTimeout) cuts off
	ReadyRetry        time.Duration // how soon a card whose environment was not ready is looked at again, default 15 s
	NotReadyBlockSpan time.Duration // a step that was not ready NotReadyBlockAfter times in a row is Blocked only when its first not ready run in the streak is at least this old, default 10 min (a short outage recovers by itself)
	DecisionRecheck   time.Duration // how soon a card at Done, kept by an open Decision, looks again, default 15 s (a criterion not passed is an owner wait, holdForGrades: no timer)
	StartGrace        time.Duration // how long a created-but-not-started container may be a start in flight before it is replaced; default TxTimeout + 5 s
	Instance          string        // label value that marks our containers, default "ao"
	Hooks             *Hooks        // tests only; nil in production
}

func (c *Config) defaults() {
	if c.Workers < 1 {
		c.Workers = 4
	}
	c.Safety = cmp.Or(c.Safety, 5*time.Second)
	c.TxTimeout = cmp.Or(c.TxTimeout, 15*time.Second)
	c.MaxAttempts = cmp.Or(c.MaxAttempts, 3)
	c.RunPoll = cmp.Or(c.RunPoll, time.Second)
	c.TimeoutUnit = cmp.Or(c.TimeoutUnit, time.Minute)
	c.JanitorEvery = cmp.Or(c.JanitorEvery, 30*time.Second)
	c.SweepEvery = cmp.Or(c.SweepEvery, 10*time.Minute)
	c.ReadyBound = cmp.Or(c.ReadyBound, 5*time.Minute)
	c.ReadyRetry = cmp.Or(c.ReadyRetry, 15*time.Second)
	c.NotReadyBlockSpan = cmp.Or(c.NotReadyBlockSpan, 10*time.Minute)
	c.DecisionRecheck = cmp.Or(c.DecisionRecheck, 15*time.Second)
	c.StartGrace = cmp.Or(c.StartGrace, c.TxTimeout+5*time.Second)
	c.Instance = cmp.Or(c.Instance, "ao")
}

// Hooks are fault-injection points for the adversarial suite. Production leaves them nil. They run INSIDE the
// transaction, at the named points: begin, after_start (after the container was started, before commit), before_commit, after_commit, and after_call (the
// outside call of a tick is made, its answer is not yet recorded: the window of design 4.6).
type Hooks struct {
	At      func(ctx context.Context, tx pgx.Tx, point string, c CardRef)
	Claimed func(ctx context.Context, card int64) // after the claim committed, before the transition starts
}

// CardRef is what a hook may look at.
type CardRef struct {
	ID    int64
	UID   string
	Title string
	Node  string
	State string
}

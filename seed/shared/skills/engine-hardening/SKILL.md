---
name: engine-hardening
description: "Use when proving a workflow engine, state machine, scheduler or job runner correct: invariants, move table, random walk, chaos soak with planted defects, mutation, flake rule, fresh-eyes review."
version: 0.1.0
---

# Engine hardening: prove a state machine holds, and prove the proof can fail

Draft 2026-11-08, distilled from one engine gate (card movement through agents and gates, on Postgres). The rules are generic.
The worked example is in the product repo under `ci/engine/` (paths at the end). Use `sw-dev` for how to weigh and fix what this finds.

A passing test proves nothing until you have seen it fail for the right reason. Every part below has a red twin.

## When to use it

Any system where records move between states under rules, with outside effects and several actors: a kanban with gates, an order
pipeline, a job queue, a scheduler, a deploy pipeline. Use it before real work flows through, and again when the rules change.
Skip it for stateless code. Budget days, not hours: in the run it came from, building took hours and the proof took days.

## 0. Setup, before any test

- Write the goal in two lines and the **always-fix list**: a state passed without the approval it names; work done twice with an outside effect;
  lost work; a record stuck with no visible reason; the product saying something untrue. Everything on this list is fixed, whatever it costs.
- Separate the **store** (where truth lives), the **surfaces** (screens, API, streams, health endpoint) and the **outside** (containers, connectors).
  The proof reads the store and the outside, and compares surfaces with them.
- Test on a copy of the system with its own database, never the owner's. Long runs: a frozen copy of the tree and a database of their own on disk.
- Decide the pass bar for the gate before you start (which parts, which numbers) and the cap on review rounds.

## 1. Invariants as code

One function per invariant, reading **only the store**, in one read-only snapshot. Each names its source (design line, owner's words).
Any test can call all of them; the soak calls them from outside the engine process.

Typical set (16 in the example): a record is in exactly one place; no gate passed without a recorded approval by an allowed decider; a queue item
is open exactly while its record waits; no live run without a position that allows it; at most one running step per record; every move has a history row;
only permitted moves happened; attempts and leases are consistent; slots and limits match the live runs; run numbering has no gaps; effects are sane.

Prove each can fail: a test **corrupts a row** and demands that this invariant, named, reports it.

Pitfalls this run hit:
- **A check that only looks at the current position.** The first "gate needs approval" read the gates of the stage the record is in. An engine that skipped an
  owner gate and reached Done showed 0 violations. Check the whole history of the record: every decision, whatever placement it was made in, has an allowed decider.
- **Approvals or evidence that mean "present somewhere".** Evidence was checked card-wide. Scope it to the run and the placement that produced it, and re-check after the verdict.
- **Invariants that share the engine's rule table** prove nothing. State them from the design, in separate code.

## 2. The move table, from independent rules

Generate every cell: position x sender (role) x command x target. Positions must cover **every state a record can be in**, not only the quiet ones
(the first table missed ready, starting, waiting_slot, waiting_infra, waiting_provider, waiting_owner and the answer command).

- Write the **rules as data first**, each with its source, **before reading the engine's rule table**: `rules.json` (id, text, source) plus a small reader that imports nothing from the engine.
  If expected and actual come from the same code, the table proves nothing. A rule with no source goes to a questions list for the owner, not into the table.
- Compare answer, status code and effect. Check all invariants after **every** cell. A refused command must change nothing (a rule of its own).
- Report the cell count, positions and senders. A short form per commit (fewer senders) and a full form nightly.
- Break one rule on purpose; the table must go red. Run it with a test graph that has the odd edge (a forward move that skips a stage), not only the seed graph.

## 3. Model-based random walk

A small **reference model**, separate code, written from the design: it is a tick simulator on purpose, because the order in which waiting items get a slot is behaviour.
Random actions (commands, approvals, cancels, failures, kills, restarts, many records) go to engine and model; after every step compare model to store
and run every invariant.

- **Seeds and replay.** An action is data; an episode's seed derives from the base seed. A failure prints the seed and a one-line replay command.
- **Shrinking.** Cut the failing list to the shortest that still fails. **Print the failure before you shrink**: the shrinker once ran past the test timeout and the message was lost.
- **Simulated time.** The model counts simulated time only. Real timers (a 30 s re-check) run out under load and fail the run for a reason that is not the engine's:
  hold the real timers while simulated time stands still.
- **Coverage report.** Every node x state reached, every action and refusing rule with counts; gaps listed. Steer the walk until a gap is reached, or argue why it cannot be.
  Watch rare actions (a "decide" was permitted once in 100,000 steps; weighting made it 11 in 10,000).
- Full form: at least 100,000 steps; short form 3,000 per commit.
- The model is not a second copy of the engine: it shares only the graph file and the rules reader.

## 4. Chaos soak

A long run (4 h in the example) of the real engines, real runtime, fake agent and fake connector, real web handlers, under a load that clicks like a person,
with a **fault catalogue** written first, and an **external checker** that reads only the store, the runtime and HTTP.

**Catalogue.** Go through every state and every outside call and ask: how can it stall here, fail here, report something untrue here? Group: agent behaviour
(hangs, silent, exits 0 with no result, garbage, oversized, claims success on a failed step, every exit code, dies mid-output); containers (kill, remove, never started,
stuck created, stop from outside); engine processes (kill -9 one or all, SIGTERM, die at hooks inside a transition); database (kill, restart, table lock, row lock, connections
exhausted, statement timeout, a notification lost); users (double click, stale tab, approve against a move, cancel during start); time (deadlines at every state); disk.
Kills are one fault type among many.

**Count the observed effect, not the injector firing.** The container really died; the query really blocked. Report `fired / observed` per fault. Set a **floor** (20 observed) per fault;
a fault below its floor is reported with its number. Pitfalls: a race counted when fired but not when one request lost; a harness fault counted before the run had ended; faults that
shared one knob and cleared each other (run one window at a time); a counter that is not a fault at all (owner clicks) in the floor list.

**Checker.** Three kinds of finding, no tolerance windows:
- *Stall*: nothing running, nothing due, no one asked, longer than a bound taken from the design's own timers (cited). Subtract time the database or all engines were down.
- *False report*: **every surface** (board, record page, inbox, event stream, counts, health, chips) compared with the store and the runtime. Take the store before and after the HTTP call and judge only
  records identical in both: a lie persists, a race does not. Include the controls a page offers (buttons) and the reason text.
- *Double work*: a container name created twice (from the runtime's event stream), an effect called twice for one key.

**The soak must be able to fail: planted defects.** One defect per check, behind a build tag (`-tags breakfixture`), switched by name: a stall, a lie on each surface, a double start, a broken invariant.
A short run per plant must exit non-zero **and report that plant's own finding**; another check catching it does not count. Pitfalls this run hit:
- **Plants never planted.** The script passed the plant name "for the report only"; nothing read it. Ten "caught defects" were clean soaks. One flag, one reader.
- **A plant the soak could not decide.** The inbox was empty almost always because the load answered each gate in under a second; the state a defect leaves was gone before the 20 s check.
  Make the load behave like a person (5-30 s to answer) and check more often. If a lie can only be seen when something rare happens, make it happen.
- A defect whose symptom cannot be seen from outside (a dead loop that keeps reporting fresh age) is a known limit: write it down, make the product's own number honest.
- **A counter that resets used as a fence.** The plants' soak found a real bug: a command reset the attempt counter to 0 and the next claim moved it back to the same value, so a slow worker
  acted on a record that had moved on. A fence needs a value that never repeats (a lease id, a sequence). Test it with the "fence is the counter alone" mutant.

**Hygiene.** Run from a frozen copy, in a supervised unit with memory and CPU caps, its own database, bounded logs, a disk budget that stops it (and says so), a free-disk floor.
Any change to the engine voids the run: the soak that counts runs on the revision the gate exits on. Never hold the suite lock; never leave a watcher running.

## 5. Mutation testing

A script that edits one rule of the engine in a scratch copy (flip a condition, drop a check, drop a history write, drop a lock, swap an order, skip the fence), runs the short suite, and
demands red. At least 30, 100 in the example. Rules:
- A stage counts as a kill only when a test **ran and failed**. A build error, a timeout, a lost database is INVALID, not killed. A mutant that hangs the suite is a finding in itself.
- Always run the control (unmutated copy) first.
- A survivor is a missing test, or an **equivalence claim**. The claim is only a claim until **someone other than the author** accepts it. In the example two of four claims were rejected: the
  state they called equivalent was reachable through an editable graph. Add the test that kills it.
- Mutants of guard rails that are switches (a build tag) belong in the same script, not scattered in the engine.
- Re-run after every fix round and after consolidation: it is the proof that behaviour did not change.

## 6. The flake rule

Every suite, 50 runs in a row idle and 50 under CPU load, no retry. A failure is a bug until the cause is known; then fix the cause, never lengthen a timeout beyond a number the design justifies.
Each suite gets its own database so it cannot fill or restart a shared one. Restart the count from 0 after a fix. In the example the rule found a real race in the test world three times
and the engine zero times. Take the cause seriously either way: a flaky proof cannot be believed.

## 7. Fresh-eyes attack, without the builder's report

An independent strong-model reviewer gets the code and the design, **not** the builder's report, not the findings list, not the fix history. Brief: "assume there are breaks; find them; prove each by running it".
Output: findings with likelihood, harm and fix size, and what **held** (so the next round does not retest it), and which existing tests, if any, cover each finding.
Do it **after** the suites are green: this is the review that found the worst bug (every suite had run on fake evidence). Then one short targeted check of the fixes, not a full round.
Ask the same of every finding: *which of our suites could have seen this, and why did none?* Fix that gap too.

## 8. What to fix: the worth-it rule

Always-fix list: fix. Everything else: likelihood (observed beats imagined) x harm against cost, including the cost of re-proving (a soak rerun). Not worth it: one line in a known-risks file
(what, likelihood, harm, why not now, when to look again). Do not loosen a check to get past a finding. Cause, class, level in every fix commit (`sw-dev`). Consolidate after each round, then rerun mutation.
Decide beforehand how many rounds the gate gets. The example ended the gate after one targeted check, on the owner's call, with the rest in known-risks.

## 9. Exit criteria (adapt)

1. Invariants hold on a gallery and each reports its corruption. 2. Move table green: full form, all senders, current rules. 3. Walk: 100,000 steps, replay and coverage printed.
4. Soak: 4 h, 0 findings, every fault at its floor, **all plants caught for their own finding**. 5. Mutation: all killed or independently agreed equivalent. 6. Flake: 50 in a row per suite, idle and loaded.
7. Fresh-eyes attack answered. Nothing is ticked on the builder's word; an independent reviewer re-runs it.

## Worked example (product repo `agent_orchestrator`, `ci/engine/`)

| Part | Where |
|---|---|
| invariants (16), corruptions | `invariants/invariants.go`; `gate/invariants_test.go` (`TestEveryInvariantCanFail`) |
| independent rules with sources | `rules/rules.json`, `rules/rules.go`, `rules/access.go` |
| move table | `gate/movetable_test.go`, `gate/positions.go`; test graph `graphs/gt-moves.json` |
| reference model and walk | `gate/model.go`, `gate/model_cmds.go`, `gate/walk.go`, `gate/walk_test.go`; world `gate/world.go` (`HoldTime`) |
| fault catalogue | `FAULTS.md` |
| soak, injector, load, checker | `chaos.sh`; `chaos/main.go`, `inject.go`, `load.go`, `check.go`, `infra.go`; driver `engd/` |
| planted defects | `chaos-plants.sh`; switches in `pkg/naive` (build tag `breakfixture`) |
| guard-rail switches proven red | `breakfix.sh` |
| mutation | `mutate.py` (`EQUIV` holds the unreviewed claims) |
| flake rule | `flake.sh`, `flake-streams.sh`; frozen copy `freeze.sh`; own database `pg.sh` |

Port it by keeping the shape, not the files: the rules reader, the invariants, the checker and the fault list are specific to the system; the harness around them (frozen copy,
own database, supervised unit, floors, plants, mutate-in-scratch, N-in-a-row) is generic and can be copied nearly as is.

# Fault catalogue of the chaos soak (EG4)

The owner's words: "the importance is the variety. not even the forced cutting, that is just one type of test. but an extensive test run to see where a workflow can stall.
states fail. falsely reported, and so forth." This list was written before the injector. It goes through the design's exit table (4.5), every state a card can be in, and
every outside call, and asks of each: **how could it stall here, fail here, or report something untrue here?**

A fault counts only on its **observed effect** (an H- fault: the run the harness misbehaved in has ended, whichever way the engine took it; the marker file alone only proves the harness did it): the container really died, the query really waited for a lock. The injector fires; a separate probe confirms; the report
prints `fired / observed` per fault. A fault with no observed effect is visible as such. Floors of the full form: every fault 20 observed effects.

## Where a card can be, and what can go wrong there

| State | It waits for | Stall ways | Failure ways | Untrue-report ways |
|---|---|---|---|---|
| ready | the next tick (5 s poll or NOTIFY) | NOTIFY lost and the poll too slow; a lease nobody lets go of; all engines dead | transition panics, database error, slow query | board says Running with no container |
| running | the container to exit; the deadline | container hangs and the deadline is not enforced; container gone and not noticed; poll never reaches it | harness exits with any code of the table, 0 with no result, garbage, oversized, lies, dies mid-output, OOM | Running chip with no container; run marked ok when the harness failed |
| waiting_gate | a person | no Inbox item, item for the wrong gate; approval lost; gate timeout never fires | approve and timeout both win; stale tab answers a later gate | gate chip with no item; item with no waiting card |
| waiting_slot / waiting_wip | a slot / a WIP place to free | the wake-up is lost and the 30 s re-check does not come; slot count wrong so nobody is ever let in | two cards get the last place; a card that waits for a person keeps one; an answered card loses its turn to one not started | "N of M slots" disagrees with the runs |
| waiting_infra (paused) | the switch | resume does not wake it | | chip says paused when it is not |
| waiting_provider | the backoff | due_at never reached; wake lost | | chip names the wrong provider or time |
| blocked | a person | no question asked and no reason visible | | board column or chip says otherwise; reason names the wrong cause |
| idle / done | nothing | | | board or card page shows another place |

## Harness (the fake harness, selected per run by a hash of the run key; marker `/outbox/fault.txt` written before the behaviour, so the effect is proven from the run directory)

| Fault | What the harness does | Expected engine outcome (design 4.5) | Observed effect |
|---|---|---|---|
| H-hang | never finishes | deadline: run `timeout`, card Blocked AGENT | marker + run status timeout |
| H-silent | no events at all, then runs to the deadline | same | marker + no log events |
| H-noresult | exit 0, no result.json | Blocked AGENT "no typed result" | marker + exit 0 + run failed |
| H-garbage | exit 0, result.json is not JSON | same | marker + file content |
| H-big | exit 0, a 12 MB result | handled without loss; no crash | marker + size |
| H-lie | result.json says pass, exit 1 | exit 1 is not in the table: Blocked INFRA; never success | marker + run failed |
| H-partial | writes half a result then SIGKILLs itself | exit 137, retried within node.retries | marker + exit 137 |
| H-oom | allocates past the memory limit | 137 + OOMKilled: Blocked INFRA naming the limit | podman inspect OOMKilled=true |
| H-limit | starts processes without end, or one of its processes is killed at the memory limit, and ends badly | retried or Blocked as its exit code says; the run keeps which limit and the last started call | ci/prod/t_exit.sh, pkg/engine/limit_test.go |
| H-exit-N | exit 2, 10, 11, 12, 13, 15, 124, 143, 99 | each as in the table | exit code in the run row |
| H-ask | the run asks the owner a question (the Inbox row the broker's ask_owner writes; the soak has no broker, so the launcher writes it) and ends its turn: exit 0, no result (ctl/ask-pct, 8%) | the card PARKS (waiting_owner, the run is `parked`, its slot is free) and waits for the owner; never a failure, never a nudge | marker + the run ended |
| U-answer (the owner) | the load answers an open question after a think time (5-30 s) through the Inbox, now and then twice | the card resumes the agent's session with the answer as the message; the second click is the same answer, once | the answer was accepted |
| H-ask-wait | the run woken by an answer meets a busy provider (exit 12, ctl/resume-wait-pct, 30%) | the card waits (waiting_provider) and tries again; the answer is not lost and not asked twice | exit 12 on a resumed run |

## Containers

| Fault | How | Observed effect |
|---|---|---|
| C-kill | `podman kill` a running run container | container state exited, exit 137 |
| C-rm | `podman rm -f` a running container behind the engine | container gone while the run row says running |
| C-created | a decoy container with the run's name in `created` before `podman run` | the engine finds `created` (status read back) |
| C-nostart | `podman run` fails before creating anything | engine history row `engine.attempt_failed` with the cause |
| C-stop | `podman stop` (SIGTERM, exit 143, no cancel) | container exited 143 |

## Engine processes (three engines on one database)

| Fault | How | Observed effect |
|---|---|---|
| E-kill9 | SIGKILL one engine | process gone (waitpid), restarted by the supervisor |
| E-term | SIGTERM one engine | process exited cleanly |
| E-die | the engine exits at a hook inside a transition: before commit, after `podman run`, after commit | exit code 3 seen by the supervisor |
| E-allkill | SIGKILL every engine at once | no engine alive for a moment |

## Postgres

| Fault | How | Observed effect |
|---|---|---|
| P-kill | `podman kill` the Postgres container, start it again | connection refused seen by the probe |
| P-restart | `podman restart` | same |
| P-lock-table | `LOCK TABLE ao.cards IN SHARE ROW EXCLUSIVE MODE` for 20 s | a backend waiting on a Lock in pg_stat_activity |
| P-lock-row | `SELECT ... FOR UPDATE` on one card for 25 s (longer than the 15 s step bound) | a backend waiting on that tuple |
| P-conns | open connections up to max_connections minus the reserved ones | the probe's own connection attempt refused ("remaining connection slots") |
| P-stmt-timeout | `ALTER DATABASE ... SET statement_timeout='150ms'` for 40 s | "canceling statement due to statement timeout" in the server log |
| P-slow-commit | `ALTER SYSTEM synchronous_commit` cannot slow: instead a long `pg_sleep` inside a held transaction on `ao.settings` | a backend in a transaction older than 15 s |
| P-notify-lost | terminate the LISTEN backends of the engines | the listener sessions gone (pid check) |

## Commands and clicks (through the real HTTP handlers)

| Fault | How | Observed effect |
|---|---|---|
| U-double | the same approve (same command id) sent twice at once | one `applied`, one duplicate, in the commands table |
| U-stale | an answer from a stale tab: old placement or visit | a `dropped` command row |
| U-race | approve and a move on one card at the same moment | exactly one wins; invariants hold | observed when one of the two requests lost (answered 4xx); two that both went through one after the other are not a race |
| U-cancel-start | cancel immediately after the card was placed | a `cancelled` run or a refused cancel, never a half state |
| U-move-restart | moves while an engine is being killed | commands answered or refused, nothing lost |
| U-pause | `paused` on and off | cards in waiting_infra, then back |

## Time, disk

| Fault | How | Observed effect |
|---|---|---|
| T-deadline | runs with short deadlines, hangs, at running; gate timeout; provider backoff | run status timeout; gate timed out |
| T-clock | the engine's clock is the database's; a clock jump on the host is not feasible without root. Not done; the walk (EG3) moves the simulated clock instead | n/a |
| D-evidence | the run directory filesystem is full for the harness (a bounded tmpfs for one run) | harness exit non-zero with ENOSPC in its marker |

## What the external checker looks for, in every state

* **Stalls.** Per state a bound derived from the design's own timers, subtracting the time Postgres was unreachable or no engine was alive. See `check.go`.
* **False reports.** Board, card page, Inbox, chips, SSE stream, `/healthz` compared with the database and with podman, card by card, at moments when that card did not change.
* **Double work.** `podman events` create events per container name (more than one is a double start); fake connector call counters per key (more than one publish is a double publish).
* **Invariants.** All 14 of `ci/engine/invariants` on a timer.

## Not covered, said plainly

* The run page: it does not exist yet (slice 2), so there is nothing to compare.
* A real clock jump on the host.
* The real broker, proxy and the walls: not built (slice 2).

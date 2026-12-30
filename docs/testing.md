# Testing Paranoia

How the product is tested. Paths are relative to the repo root. When a script changes, change this page with it. Sections 3 and 6 still name some suites by the milestone item
they came from (M0.1 ... M5.5); `ci/features.yaml` maps each script to its feature.

## 1. Where things run

- **Build and test happen on the host as the CI user `ao_ci`** (a dev-box install, `docs/install.md`), with the Go toolchain of `ops/pins.txt`, offline from `vendor/`. A
  development machine needs no Go toolchain. Work in a git worktree, never in the main checkout.
- **Per pull request (the merge gates):** Forgejo runs `.forgejo/workflows/gates.yml` on the runner labelled `gates`, which runs `ci/merge-gates.sh` as `ao_ci` from a checkout of
  the PR head: build, every `ci/gates/*.sh`, gofmt, the harness contract on a release-shaped copy, then only the suites the change needs. `ci/features/features.py` selects them
  against the PR base from the map `ci/features.yaml`: `fast` (go vet and go test of the touched packages, their importers, and the packages whose tests read a touched file),
  then the backend and UI suites of the features whose owned paths changed. A docs-only change runs the gates only; a change to `go.mod`, `vendor/` or a CI rig path no feature
  owns runs every suite. The chain (`ci/chain.sh`) takes `/srv/ao_ci/ci.lock` once, and the job removes what it made when it ends; a killed job's leftovers are removed by the next one. Main's protection
  requires the check `gates / all (pull_request)` (`ops/forgejo/repo.sh`). `.forgejo/workflows/smoke.yml` runs vet and build on every push.
- **A card's own test scripts, before the review:** on a card's pull request to `next` that changes a file in a suite's folder (`ci/features/<feature>/`), `.forgejo/workflows/card-scripts.yml`
  runs `ci/merge-gates.sh scripts` as `ao_ci`: the build, then only the listed suite scripts the branch adds or changes, a `nightly` one in its full form, through the same chain as the
  merge gates, with no gates and no Go tests. A changed `lib/` file selects no script: the scripts that use it run on the pull request to `main`. Scripts under `ci/box/` and `ci/real/` never run here.
- **What a CI job can reach:** `ao_ci` and its containers open no connection to a private network and have no Tailscale (`docs/install.md` section 1); its own services, the
  Forgejo of the box and the Internet stay. `ci/features/ops/ci-network.sh` proves it: `rig` anywhere without root, `server` as `ao_ci` on the CI server.
- **One package while writing a test:** `ci/modtest.sh WORKTREE ./pkg/x/ [TestName]`, run as root, copies the worktree for `ao_ci` and runs that package against the CI
  Postgres under the CI lock. Never `go test ./...` on the host: the host's time is shared by every gate.
- **One suite by hand:** `ci/features/run.sh <feature>-backend|ui` (as `ao_ci`); `ci/run.sh` runs the static checks (`ci/checks.sh`).
- **Off the host:** `ci/offbox/test.sh [go test args]` runs `go test -count=1 ./...` on any machine with rootless podman, git and python3 (a laptop, a CI runner), with nothing of
  the host: a throwaway Postgres (`IMG_PG`) and the Go container (`IMG_GOLANG` plus jq, `ci/offbox/Containerfile`), both `--network none`, meet on a Unix socket; vendored modules,
  no proxy; the database required (a missing one fails by default). Any skip fails the run unless `ci/offbox/box-tests.txt` names the test with its class (box, external,
  everywhere, tool) and reason; a listed test that ran fails it too (`ci/offbox/summary.py`). A test that failed because a program is not there is named with the program. `ci/gates/offbox-box-tests.sh` asks for the list line already on the card: it reads the test files for the helpers that need a box. It takes about 12 to 14 minutes on 2 CPUs; the critical path is `ci/engine/gate`.
  The run's JSON stays in `~/.cache/ao-offbox/last-run.json`.
- **Root halves** (`ci/box/`) need root, the real users, Postgres and OpenBao, and some touch real state: an operator with root runs them by hand. Read each script's header first.
- **Release acceptance:** owner journeys in a real browser against a fresh install on a VM (`ci/acceptance/README.md`).
- Nightly (optional, off by default): the Forgejo workflow `nightly.yml` runs `ci/run-all full` (a quiet box needs about 3.5 to 4 h) at 03:17 UTC. Switch: Forgejo → paranoia → Settings → Actions → Variables → `NIGHTLY` = `on` (absent = off, the default on every box; the job's `if: vars.NIGHTLY == 'on'`), or Actions → nightly → Disable. **While enabled it holds the single gates runner (capacity 1) for 3 to 4 h, so every merge check queues behind it** (and it holds `/srv/ao_ci/ci.lock`). The merge check already tests every change.
- A run is a process tree its unit owns. `ci/lock.sh` is the unit's main process and holds `ci.lock`; stopping the unit (or its timeout) TERMs the whole cgroup (`KillMode` is the default, control-group) and the lock is kept until nothing of it is left. The shared stack (`ci/services.sh`, `ci/engine/pg.sh`) starts in a `systemd-run --user --scope` of its own, so it is not in that cgroup. Proof: `ci/harness-proof/P0c-ci-lock.sh` (in M0.6). Never `flock` `ci.lock` yourself.
- `ci/run-all [slice|full]` (slice 5, pace): both forms run the checks and EVERY item; the full form also runs the two heaviest gates of M1.2 (the adversarial suite `ci/engine/suite.sh` and the break test `ci/engine/breakfix.sh`) and EG in its full form (`CI_FORM=full`: 100,000-step walk, every mutant, the all-sender move table, the 10-minute chaos smoke, the plants); the slice form runs EG short (`CI_FORM=short`) and leaves those two to the nightly or a hand run. Items run in two lanes at once (wall: M0.6, M2.*, M3.*, M5.4, which share the egress proxy and its log; rest: the others, each with a database and a port of its own), one after another inside a lane, then M0.5 (it restarts the shared Postgres), M1.3 (three browsers), EG and M1.2 alone, one after another: a first try with three lanes ran the box out of memory (an app process was OOM-killed) and EG's chaos smoke restarted the shared Postgres under the others. A stopped run leaves no `last-run.json` (it was once read as the previous run's green), and `ops/slice-end.sh` demands the file's revision to be HEAD. Run once, not twice: the nine `ci/prod/t*.sh` (M2.3 runs exactly these; run-all no longer runs them again) and M1.2's pkg/engine unit run (`RUNALL_CHECKED=1` after the checks passed). `ci/services.sh` takes a lock so three lanes can ask for the stack. `last-run.json` has `form`, `seconds` and `seconds_by_item`. Per-commit short form: `ci/run.sh` (checks) and `ci/run.sh <item>`, as before.
- Tests never touch the owner's instance (port 8310). The CI instance uses 8410-8412 and its own databases. Output of a script is its evidence: every line is `PASS` or `FAIL`, the end is `ITEM RESULT: ALL PASS`.

## 2. Map

| What | Short run | Full run | Time |
|---|---|---|---|
| Static checks, unit tests, gates | `ci/run.sh` (= `ci/checks.sh`) | same | not measured |
| One item | `ci/run.sh M1.2` | same | see section 3 |
| Everything an `ao_ci` run can do | `ci/run-all slice` (or `systemctl --user start ao-ci-slice.service`); `ci/run-all full` is the nightly | same | see `seconds` in last-run.json |
| Root halves | `ci/box/run.sh M2.2` | `ci/box/run.sh all` | not measured |
| Engine gate proof | `ci/run.sh EG` | `CI_FORM=full ci/run.sh EG` | about 5 min / hours |
| Adversarial suite | `ci/engine/suite.sh t1a a5` | `ci/engine/suite.sh` | about 11-20 min |
| Guard rails go red | `ci/engine/breakfix.sh` | same | not measured |
| Chaos soak | `ci/engine/chaos.sh 60s --scale 40` | `ci/engine/chaos.sh 4h --floor 20 --detach` | 1 min / 4 h + drain |
| Planted defects | `ci/engine/chaos-plants.sh stall` | `ci/engine/chaos-plants.sh` (all 10) | about 30 min for all |
| Mutation | `python3 ci/engine/mutate.py --sample 14 -j 3` | `python3 ci/engine/mutate.py -j 3` | about 2 h |
| Flake rule | `ci/engine/flake.sh 5 unit` | `ci/engine/flake.sh 50 <suite> load` | see section 4 |

## 3. What each script does

### Always run: `ci/checks.sh` (every `ci/run.sh`)
`gofmt -l`; `go vet ./...`; starts the CI Postgres; `ci/deps.sh` (only modules in `ci/allowed-deps.txt`); `ci/imports.sh` (each package imports only what `ci/imports.txt` allows);
`ci/generic-names.sh` (no project, site or stack names anywhere); `ci/role-lint.sh` (no `<tag>` patterns in seed texts: a provider answers 403 to them);
`go test ./...` on a real database (a missing database fails, never skips; `AO_ALLOW_NO_DB=1` is the one way to skip the database tests); builds `bin/` and `bin/engd`; then every `ci/gates/*.sh`.

### Gates (`ci/gates/`, run by checks.sh; each is first shown to flag a bad sample)
`agentfs-only.sh` (host reads agent files only through `pkg/agentfs`), `secrets.sh` (gitleaks on the tree and on the commits of the change; needs gitleaks, and `secrets-selftest.sh --stand-in` tries the scripts around it without), `argv-secrets.sh` (no secret on argv), `canary.sh` (no secret-looking value in repo or saved output), `lists-merge.sh` (two cards' additions to `ci/imports.txt`, `ci/features.yaml` and `ci/gates/root-run.txt`, one entry a line, merge without a conflict; `.gitattributes` gives these three files git's `union` merge and no other),
`integrity.sh` (see below), `offbox-box-tests.sh` (each test that does not run off the box is listed once, exists, can skip, and the list stays under the gate's ceiling), `licence-check.sh` (no AGPL/SSPL), `no-host-git.sh` (the host never runs git), `pg-container.sh` (no script names the shared Postgres; a run on its own database cannot stop it),
`static-sha.sh` (vendored frontend files match `web/static/SHA256SUMS`), `screens-no-sql.sh` (the screens on services hold no SQL), `service-tests-no-db.sh` (the domain and service
tests reach no database and pass with no `AO_TEST_DSN` in under 60 s), `mirror-write-only.sh` (no product code reads `projects.skills` or `projects.mcp_slots`, the mirror a
rollback reads; the env version holds them since 0731).

### Code integrity: `ci/integrity.sh`
Reads git and the source. Stops (exit 1) for: a function or file with 3 or more fix commits in the round; a class fixed twice (the `Class:` line); a function over 80 lines or a file over 600 that grew since the base
(`ci/integrity-base`); a rule with one owner written in more places than at the base. Reports net growth of non-test lines. `ci/integrity.sh --selftest` (`integrity-selftest.sh`) builds fixture repos and demands each stop.
It is a trigger to look, not proof of quality. Skipped, with a message, in a copy that has no `.git` (the box copy has none: run it in a clone).

### Feature suites (`ci/features/<feature>/`, listed in `ci/features.yaml`; run by `ci/run-all`, by a chain's selector, and singly by `ci/features/run.sh <feature>-backend|ui`). The milestone item names below are their old names; `ci/features.yaml` maps the scripts.
| Item | Does | Proves | Does not prove |
|---|---|---|---|
| M0.1 | green from a clean copy; a new import, a project word, a tagged seed text each fail; build needs no network | the policy checks bite | |
| M0.3 | the app on the CI instance (8410): login, auth, kill -9 survival | login and restart basics | production half is `ci/box/M0.3.sh` |
| M0.5 | `ci/services.sh` stack: digest-pinned images, Postgres on a socket and on disk (not tmpfs), Playwright, nightly timer | the test stack | |
| M0.6 | harness proofs P1-P4 on the fake provider: Pi and the Claude CLI, MCP over HTTP and HTTPS, the browser under the walls | no cost, no secret | the real-key part (`ci/box/M0.6.sh`) |
| M1.1 | `pkg/graph` against every seed graph and every negative case | graph validation | |
| M1.2 | `pkg/engine` units on a real database; harness contract; the adversarial suite; `breakfix.sh` | the tick engine and its guard rails | not the walled launcher |
| M1.3 | board, card page, Inbox in a real browser at 1440 and 375, mouse and touch, raw POSTs, SSE across a restart, in chromium, firefox and webkit, each on a fresh database; the settle check first | the GUI behaves | production half is `ci/box/M1.3.sh` (read-only) |
| M2.1 | the launcher and its walls: argv, read-only, per-run internal network, squid and its ACL helper, limits, fail closed | the walls hold | host-level install is `ci/box/M2.1.sh` |
| M2.2 | the broker against a stand-in vault, back end and provider; gateway table; write logged `sent` first; grants end at deadline; tool caps; then the rails | broker rules | real users and real vault: `ci/box/M2.2.sh` |
| M2.3 | fake harness contract, T-EXIT (every exit-table row), tests 1, 2, 9, 10 through the real launcher and broker | exits and recovery | real model behaviour |
| M2.4 | readiness (every row of design 10.1), hostile files, secrets in the agent's reach, source gates, `ao janitor --dry-run` | readiness and file safety | |
| M2.5 | a card of the seeded `check` project goes Refinement, Build, QA, Done, both gates clicked in a browser, every run walled. `M25_TARGET=prod` runs it on the deployed instance (needs an owner-role login) | the flow end to end on the fake | a real agent |
| M3.1 | the real harnesses: both trees staged from the pins with our glue, `sockfwd` and a manifest; `ao harness install`; each passes `ci/harness-contract/real.sh` (every verb, the exit table, T-CAP: turn cap, soft deadline, the proxy's cap, a context stop, each ending in 15 with a report; events translated while the agent runs; role.md plus ready.md as system text; the key only as environment); the M0.6 proofs P1-P3c still hold; the tool images build and are recorded by digest | the glue follows the contract on the fake provider | any real model: that is `ci/box/M3.1.sh` |
| M3.2 | Pi in the walled launcher with the real broker against the fake provider as a stand-in (`llm.wall.test`): agents set through the Setup page; rendered role.md/ready.md/history.md; the collected log; the run page and its SSE; Cancel and Re-run; a Config save changes the next run; ask-owner and the answer; a read-only run told to write; Pause; then `ci/pw/t_m32.js` in a browser | the product path of a real harness | a real model (`ci/box/M3.2.sh`) and the CLI harness through the broker (root half, real vault) |
| M3.3 | the Setup page: Go tests of `web/screens/setup` (new versions, refusals in words, owner only), the Setup and Pause parts of M3.2, and the root half with a real tool call on a free OpenRouter route | Setup and Config | |
| M3.4 | the checkpoint: a real card to the Refinement gate, Send back, the agent answers. Default target: the CI instance with the stand-in provider (proves the script). `M34_TARGET=prod`: the deployed instance, by `ci/box/M3.4.sh run` | the script and the flow | the real model unless run as the root half |
| EG | the Engine gate: see below | card movement and gates | see section 5 |

### EG, the Engine gate (`ci/features/engine/engine-gate.sh`; the kit is `ci/engine/`, generic form in the `engine-hardening` skill)
Short form (every commit, about 5 min): EG1 invariants (14, each with a corruption proof), EG2 move table (short form: 5 senders), EG3 walk of 3,000 steps against a reference model,
EG5 a sample of 14 mutants, EG4 a 60 s chaos smoke. Full form (`CI_FORM=full`): walk of 100,000 steps; move table with all 8 senders; every mutant; chaos smoke 10 min; all 10 plants.
Not in either form: the 4-hour soak and the 50-run flake rule (run by hand on the revision the gate exits on).

- `ci/engine/invariants/`: one function per invariant, reading only the database. `ci/engine/rules/`: the independent rules (`rules.json`, each with a source).
- `ci/engine/gate/`: `go test` package. `TestMoveTable` (cells: position x sender x command x target; invariants after each cell), `TestWalk` (env `WALK_SEED`, `WALK_STEPS`, `WALK_EPISODE_STEPS`,
  `WALK_FROM`, `WALK_EPISODES`, `WALK_NOSHRINK`; a failure prints a replay line), `TestEveryInvariantCanFail`, `TestGoldenPathToDone`, and one test file per fixed defect.
- `ci/engine/suite.sh`: adversarial suite, real podman, the real engine (`ci/engine/engd`) and the fake harness, one database and one instance label per test. Tests: t1a-t1d (kill -9 / outside kill / vanished container /
  crash after `podman run`), t2 (SIGTERM, Postgres down and restarted, five runs), t9/t9b/t9c (absolute deadline, engine dead, crash loop), tgate (720 h gate), t10 (duplicate events), a1-a19 (panic, process-killing card,
  hung transition, lost connection, 30 runs under backend kills, bad image, approve at the due time, lost node, give-back of attempts, janitor, hung inspect, stale approve, slot and WIP locks, hung podman, slow start, exit 143).
  `KEEP=1` leaves a test's database and engines for inspection. A bare name runs only that test.
- `ci/engine/breakfix.sh`: for each guard rail (14) builds the driver with `-tags breakfixture`, switches the rail off by name (`AO_NAIVE`), demands red, then green with it on.
- `ci/engine/chaos.sh` and `chaos/`: the soak (see FAULTS.md for the catalogue). Runs from a frozen copy in `/srv/ao_ci/soak/<tag>`, own Postgres, own ports, under `systemd-run --user` with `--detach`.
  Logs `/srv/ao_ci/data/chaos/<tag>/chaos.log` (`grep FOUND`), `report.txt` at the end. Stop: `systemctl --user stop ao-soak-<tag>`. Exit 1 on any finding or a floor missed.
  Options: `--floor N`, `--plant NAME`, `--scale F` (faults F times faster), `--cards`, `--engines`, `--nofaults`, `--tag`; env `SOAK_BUDGET_MB` (default 3072; the final soak used 6144).
- `ci/engine/chaos-plants.sh [plant...]`: ten planted defects (stall, dead_loop, board_lie, chip_lie, card_lie, inbox_lie, sse_lie, health_lie, double_start, invariant). Each short soak must fail and report that plant's own finding.
- `ci/engine/mutate.py [-j N] [--sample N] [--list] [id...]`: edits one rule in a scratch copy under `/srv/ao_ci/data/mutate`, runs graph tests, golden path, 2,000-step walk, corruptions, move table, engine units. 104 mutants in the final run
  (99-100 killed, 4 argued equivalent in `EQUIV`, waiting for an independent reviewer). Build errors and timeouts are INVALID, not kills.
- `ci/engine/flake.sh N SUITE [load]` (suites: unit, adversarial, movetable, walk, invariants): N runs in a row, no retry, own Postgres per suite (`pg.sh`). `flake-streams.sh` runs the three streams beside a soak from a frozen copy.
- `ci/engine/freeze.sh NAME` copies the tree to `/srv/ao_ci/frozen/NAME-<rev>`. `ci/engine/pg.sh up|down NAME` makes a disk Postgres of its own (`aoeg-pg-NAME`).

### Production-shaped tests (`ci/prod/`, run by run-all; they reuse the suite's scenarios on the walled launcher and the real broker)
`t01.sh`, `t02.sh`, `t09.sh` (long form: `AO_T9_UNIT=3`, nightly 30), `t10.sh`, `t_exit.sh` (exit table; a row the engine does not implement prints NOT RUN), `t_verdict.sh` (a report must be true: the agent's `submit_result`
beats any file), `t_rerun.sh` (work is not lost on retry or Re-run), `t_ready.sh` (nothing starts until ready), `t_janitor.sh`. **A file here only runs if it is executable**; `lib.sh` and `walls-stack.sh` are sourced.

### Walls and broker rails
`ci/wall/breakwall.sh` (each wall switched off must turn its tests red), `ci/wall/squid-unit.sh` (the proxy unit keeps its attachments after a kill), `ci/broker/breakbroker.sh` and `mutants.py` (broker rules and 11 mutants).

### Browser (`ci/pw/`)
Playwright in the pinned podman image: `ci/pw/run.sh <script.js>` (env `BASE`, `LOGIN`, `PASSWORD`, `BROWSER`, `SCRIPT=new|old` for the settle check). Scripts: `t_auth`, `t_board`, `t_modals` (compares with `ci/mockup`, screenshots for a person), `t_roles`
(a member is refused at gates), `t_settle` (the page answers and stops mutating), `t_smoke` (read-only), `t_m25`. M1.3 runs them in three engines; `BROWSERS=chromium` for a quick run. Never use the Claude browser pane for these.

### Slice 3: the real harnesses (`harness/`, `ci/harness-contract/real.sh`, `ci/harness-bench/`, `ci/prod/m3lib.sh`, `ops/harness-stage.sh`, `images/tools/`, `pkg/boximages`)
- `harness/pi/run` and `harness/claude/run` are the glue; `harness/lib/common.sh` is what they share (installed as `lib.sh` in each tree, so a tree is self-contained and its hash covers it). `cmd/sockfwd` is the static
  forwarder from a loopback port to the broker's socket. `ops/harness-stage.sh DEST` stages both trees from the pins (hash checked) with glue, `lib.sh`, `sockfwd` and `manifest.json`; `ci/harness-proof/stage.sh` calls it for the CI box.
  `ao harness install DIR [--contract-ok] [--proof PROOFS.json] [--current]` records a tree (manifest, tree hash) and is what deploy uses; `--proof` marks it only when a release's
  proof is of exactly its hash (v3 M3 §4.6, `ao harness hash DIR` prints that hash). A tree with no contract mark cannot be used by an agent. A release's trees are staged by
  `ops/harness-stage.sh --release` (fake too, modes normalised) and proven by `ci/harness-proof/prove-release.sh`; `ci/gates/harness-proof-matches.sh` holds the proofs to the trees
  and `ci/features/ops/harness-proof.sh` proves both offline.
- `ci/harness-contract/real.sh pi|claude` is the contract and T-CAP against the fake provider (`ci/fake/fake_provider.py` has modes `factorycap` and `context` and scenarios `submit`, `askowner`, `answered`, `writeattempt`).
  `ci/harness-contract/run.sh` stays the contract for the fake harness.
- `ci/harness-bench/`: S2b's T1, T3, T4 on a scratch repo (`bench/` of an operator's config directory, `AO_CONFIG_DIR`; not part of this repository). `run.sh pi|claude task n [model]` is one real run (needs the
  harness key in the environment and `localhost/ao-bench:1`); `bench.sh "pi claude"` alternates the two and prints the table. A provider failure (exit 11-13) is reported as infra and repeated once. It is called by `ci/box/M3.1.sh`, never by CI.
- `ci/prod/m3lib.sh` (sourced, NOT executable: an executable file in `ci/prod/` is run by run-all) boots the slice-3 instance: database, seed, harness install, the stand-in provider and environment, broker, app, login.
- The wall stack has a third stand-in host for this: `aoci-wall-llm` (the fake provider as `llm.wall.test:8080`; 8080 because squid's Safe_ports allow only 80, 443, 8080, 8443), on a private address that `private-ok.conf` names.
- `ci/real/M3real.sh` (not in `ci/items/`: run-all runs every item and this one needs the provider keys) is the real-model half of M3.2 and M3.3 on a CI instance; the keys come from the root halves `ci/box/M3.2.sh`
  (`SECTION=tro`: T-RO with real agents) and `ci/box/M3.3.sh` (`SECTION=route`: the architect on a free OpenRouter route by Config alone, a real tool call through the proxy) via `ci/box/m3real-body.sh`, which reads them from the real
  vault (read only) and hands them by environment to `ci/fake/vault.py`, a stand-in vault the CI broker talks to. The keys are never written to a file.
- Box images (the tool images): their one list is `images/tools/images.txt` (embedded; pkg/boximages). `ao box-images build [--all] [--record]` builds, as the user whose podman runs the agents, each image that is missing or whose recipe changed (label `ao.recipe`: the hash of its Containerfile and its base's), runs its checks, and with `--record` records each digest as the next version of every environment that names it (`ao admin env-image`). A deploy runs it with `--record`; `ao box-images status` says `not ready: ...` (install.sh's `RESULT box_images`); the Health page's Box images box shows each image and starts the same build (Build, owner). A card whose image is missing Blocks INFRA (`image_missing`) with a link there (`cards.blocked_fix`). Gate `ci/gates/box-images-built.sh` holds that every image the code names is in the list and that nothing else lists them.

- Secrets in what a run stores (slice-3 review, finding 2): `harness/lib/common.sh` removes the run's secret values (by value, from the environment names it knows plus `FACTORY_SECRET_ENV`) from the agent's stdout and stderr before any file is written, and again from the outbox and the harness's own session files when the run ends or is stopped; `ci/harness-contract/real.sh` proves it for both harnesses with the fake provider scenarios `leakenv` and `leakloop` (the control asserts the key did come back to the model). The app asks the broker (`POST /redact/<run>` on the admin socket) to clean a transcript and the log lines before it shows them, and shows nothing when the broker does not answer (`web/screens/runs/runs_test.go`, `pkg/broker/admin_test.go`). `pkg/redact` is the Go rule; `ao admin scrub` applies it in place to files and (with `--db`) log lines.

### Slice 4: memory, skills, provisioning (`ci/items/M4.*.sh`, `ci/prod/m4lib.sh`)
Memory is hms (harness-memory, M7.0). All six items use the CI instance's OWN hms (`ci/stack up hms`, unit `aoci-hms`, 127.0.0.1:18766, a home and a token directory of its own under `/srv/ao_ci/hms`; the CI brokers write its token files).
It is BUILT from the hms source at the pin (`HMS_COMMIT` in `ops/pins.txt`): `ops/hms-sync.sh` puts `git archive <pin>` of the memory service on the host, `ci/box/run.sh memory-ci` builds `/srv/ao_ci/hms/bin/hms`, the binary that `ops/memory/install.sh` installs at
deploy; `ops/slice-end.sh` runs both first. A real hms is used because tenancy, the staged-note label and the token files are hms's own behaviour; the Go tests start an hms of their own from that binary (`AO_TEST_HMS_BIN`, with `AO_REQUIRE_MEMORY=1`
a missing binary is a failure, not a skip).
`m4_up` (`ci/prod/m4lib.sh`) adds a fresh seeded database, a stand-in vault that keeps writes in memory (`ci/fake/vault.py` with `FAKE_VAULT_WRITABLE=1`) and the real broker with its admin socket.
- `M4.1`: `pkg/memory` against a real hms (tokens minted into a vault stand-in, hms's token file written by the broker, a staged note and its mark, verify, an interrupted creation finished by a re-run, isolation between namespaces, a read token cannot write), `pkg/broker` `TestAMemoryMountPresentsOnlyTheRunsOwnTokensAndTools` (ro and rw: the mount's tool list, the run's own token per mount, `project` passed through as sent, no `origin`; since 0101 the memory servers are ordinary `mcp_servers` rows with a templated credential and hms resolves the project from the token), `pkg/ready`, `pkg/render`; then `ao memory seed` twice end to end (every namespace more than zero, the same on the second run), the three servers as rows with the templated credential, a token row for every (project, agent) pair, the token files' mode and digests.
- `M4.2`: `pkg/skills` (seed is a commit only when skills differ, an export per commit, clone left alone, take-back in a container with no network and main untouched; needs `AO_TEST_GIT_IMAGE`, an image with git, `localhost/ao-tools-build:1` on the CI user), the `/skills` and `/skills-new` mounts, `skills_commit` on the run, `ao skills seed`.
- `M4.3`: `ci/transcript-check/check.sh` on stored fixtures: it must FAIL, with no model, on a transcript without recall, without the skill read, with a failed read, with no tool at all. The real runs are `ci/box/M4.3.sh`.
- `M4.4`: the staged-notes page tests (listing with the writer, Verify and Retire, a history row each, only the owner).
- `M4.5`: `ci/recall/run.sh` (`ci/recall/score.py`: the seed's questions asked of the CI hms's own `recall` over MCP with the owner's token, plain and `layer:memory`) over the seeded namespaces; the baseline is `recall-baseline.json` in the evidence directory; under 60% first position is a FLAG.
- `M4.6`: the dialog tests (complete by itself, a failed step shown with Retry, an interrupted creation finished, words for a refused name, only the owner), the readiness rows, and `TestARunOfOneProjectCannotReadAnotherProjectsMemoryOrVault` (real attempts, saved to `$AO_EVIDENCE_DIR/M4.6-isolation.txt`); then `ao provision` twice with the token file deleted in between (the same five digests come back from the vault).
Root halves: `ci/box/M4.1.sh` (the deployed instance: ao-hms as ao_hms on the binary CI built, the token directory's owner, group and mode, the token writer gone, the broker unit still `NoNewPrivileges=yes`, every namespace counted by hms, the token files, no token in the journal, skills.git); `ci/box/M4.3.sh [claude|pi]` (a person starts it: one card in the throwaway `check` project with a real model, `ci/real/M43prod.sh`).

### The install's shell logic (`ci/features/ops/install-profile.sh`, ops-backend, per change)
No root, box or VM: `part_choice` and `profile_rule` of `ops/instance.sh`, `prebuilt_ok` of `ops/release-recv.sh` (a changed, extra or missing binary and another commit's tree are
refused), `ops/install.sh`'s refusals before it writes (devbox to product, a CI key without `--profile devbox`, devbox without a key, `--profile` on an instance; run on a copy of
`ops/` whose `/etc/ao_app` is a temp dir), and every timer enable behind its first-install test. The install itself is proven on a fresh VM by the release acceptance (`ci/acceptance/`); `docs/install.md` is the operator's page.

### Root halves (`ci/box/`)
`M0.2` (install twice is identical, migrations, older binary refuses newer schema), `M0.3` (production login, read-only), `M0.4` (OpenBao layout, policies, refusals; scans output for secrets), `M0.6` (real keys, real MCP, vision; P6 uses a real model
account and is started by a person only), `M1.3` (deploy, read-only look at the live app), `M2.1`, `M2.2`, `M2.5` (switches the owner's instance to walls and runs M2.5 against it with a throwaway login; section 5 proves that the owner's `/etc/ao_app/never-hosts` reached the setting and that the proxy's helper refuses each of its hosts although a run's list names them; `ops/deploy.sh` refuses to deploy without that file). `M3.1` (the bench with real keys: Pi on a free OpenRouter route, the CLI on Haiku, alternated), `M3.4` (`prepare` the deployed instance for real agents, `run` the checkpoint with a throwaway owner login). `scrub-secrets.sh find|scrub` (finds, and takes out in place, the current provider keys and tokens in what runs stored: the CI instance and the `check` project of the owner's instance; values only through pipes, counts and paths only; a planted-value control first). `real-leak.sh pi|claude` (ONE real-model run each, `ci/harness-bench/leakproof.sh`: a `deliver` whose marker another harness wrote must end 0 with a session_note, and the key the agent printed through its tools must be in no stored file; Pi on the paid deepseek route is refused under 0.30 USD of the key's daily limit; not in `all`). `layout.sh` converges the vault layout;
`clear-ci-cards.sh` removes cards a test user made. These touch real state: read the header first.

## 4. How long

Known from the run notes: EG short about 5 min. Adversarial suite 11-15 min under load, about 20 min idle. 100,000-step walk 37-62 min; a 10,000-step walk 10-19 min under load. Full mutation about 2 h (17:53 to 19:50).
All plants about 30 min. Soak 4 h 03 min including the drain. Flake: 50 runs of the adversarial suite take about 10 h; the other suites far less. Not measured: checks.sh, run-all, breakfix.sh, the box halves.

## Versions, and what each one needs

The number says how much changed, and how much changed says what has to be tested (the owner's rule, 2026-12-23). A module is a feature of `ci/features.yaml`.

| Version | What changed | Tests | A freshly installed machine | Publishing |
|---|---|---|---|---|
| 2.2.**x** | one module, which can be checked by itself | the gates of the change: that module's suites and what builds on it | not needed | goes out when the tests are green; nobody is asked |
| 2.**x**.0 | several modules, or a changed way of working | the full gate run | only when something that installs or migrates changed (`migrations/`, `seed/`, `images/`, `harness/`, `connectors/`, `ops/install*` and the like); then with the owner journeys | goes out when the tests are green; the owner is told, not asked |
| **x**.0.0 | new features, a new way of using Paranoia | the full gate run | always, with the owner journeys and a page check without findings | the owner says yes |

- The third number goes up by itself with every merge to main (`ops/version.sh`). The first two stand in `VERSION`; the pull request that needs a new one changes it. `ci/gates/version-fits.sh` asks for it, and says whether a freshly installed machine is needed.
- A change of one module that installs or migrates needs the fresh machine too. The number does not decide that, the files do.
- **Never left out, whatever the number:** the scan of the public copy for secrets and private values (`ops/public-copy.sh`). A push to a public place cannot be taken back.

## 5. What this does and does not prove

- Proved with an independent reviewer: engine crash safety, gates and moves against stated rules, no false report on board, card page, Inbox, stream and `/healthz` under 4 h of mixed faults, 10 of 10 planted defects caught.
- Real models: the CI suites run the real harness binaries against a fake provider (no model, no cost). Real-model behaviour is checked only by the root halves and the release
  acceptance. Not proved by CI: several hosts, the loop-age half of `/healthz` from outside, a real clock jump, IPv6, host-side readiness probes beyond their unit tests.
- A green builder run is not a pass: an independent reviewer re-runs and tries to break it.

## 6. Traps

- `ops/fmt.sh` and `ops/vendor.sh` run as the box's admin user on a copy of this working tree (uncommitted edits included) and bring back only what they changed; nothing comes from the CI user's tree.
- Do not sync while a suite or soak runs from `/srv/ao_ci/src`. Long runs use `freeze.sh`. Any change to `pkg/engine`, `pkg/graph`, `pkg/contract` voids a soak in progress.
- The shared CI Postgres is on disk now but is shared: use `ci/engine/pg.sh` for long runs; run the gate package alone (`GT_PG=eg`); `ci/services.sh down pg; up pg` cures a dead one (it holds only test databases).
- Name containers and processes when you clean up. Never `podman rm` or `pkill` by a label or pattern; one such command removed the shared Postgres, the proxy and another worker's scratch database.
- End what you start: waiters, watchers and test processes outlive their worker and hold `ci.lock` or a port. Check for old `bin/ao`, `broker.test`, `podman events`, `chaos` processes before a run.
- A box under load (load average above about 15) makes timing tests and the soak's checks fail for reasons that are not the product's. Run the soak and plants on a quiet box.
- `positions.go` and `golden.go` are non-test files of the gate package: a helper they call cannot live in a `_test.go` file.
- Do not `git stash` with staged hunks; do not `git add -A` in a shared tree.
- A file in `ci/prod/` that is only sourced (`lib.sh`, `walls-stack.sh`, `m3lib.sh`) must NOT be executable, and a new `ci/prod/t*.sh` must be, or run-all skips it. A new item script is picked up by run-all by name (`ci/items/*.sh`).
- A step name with a slash in it breaks the log file name in `EG.sh`. M0.4 and `layout.sh` write to real OpenBao: a person with sudo runs them.
- `ci.lock` can be held back to back: the 50-run flake stream of the adversarial suite re-takes it as soon as it lets go, and `flock` does not queue fairly, so a waiter can starve for hours. Slice 3's own runs took their own lock
  (`/srv/ao_ci/s3.lock`, niced) while that stream ran; they touch none of what the stream uses (its own Postgres, containers named `aoeg-*`, a frozen copy). Do the same only for that reason, and say so.
- A box script that rewrites `/srv/ao_ci/src` (`ops/sync.sh`, `rsync --delete`) while another job of yours runs from it changes the scripts under that job. Sync only when none of your jobs is running or queued.
- `curl -d password=...` puts the password on an argv: send it on stdin (`printf ... | curl -d @-`). The `argv-secrets` gate fails the check if a script does not.
- Never put a secret on a command line; use stdin, an environment name or a descriptor (`secret_in` in `ci/lib.sh`).

### Slice 5 (the software workflow)
- `M7.0` additions (D17): `pkg/mcpreg` (the one registration: `Check` with no database; the seed never overwrites a row the owner saved; removal refused while a slot or environment uses the server), `cmd/ao` `TestMcpAddFlagsBecomeTheRegistration`, `web/screens/setup` (the MCP box of the project settings: template alone, and the owner-only add/edit/remove with the slot it fills), `pkg/memory` (the recall block holds real hits only, a hostile note cannot break out of it, the query, the status), `pkg/broker` `TestTheStartOfARunRecallsForTheCardAsTheRunsOwnAgent` / `TestARecallThatFailsIsRecordedAndHoldsNothingBack` / `TestTheNotesARunWroteAreCountedFromTheGatewaysRecord`, `pkg/render` `TestReadyMdHoldsTheRecallOfTheStartWithoutTheAgentAskingForIt`, `web/screens/work` `TestTheCardSaysWhatAFinishedRunLearned` / `TestTheCardPageSaysLearnedNothingFromTheGatewaysRecord`, `pkg/launcher` `TestPrepareRecallsBeforeTheRenderThroughTheRunsSocket` / `TestARecallThatErrorsDoesNotStopPrepare` (no database: Prepare with a stub podman), `pkg/broker` `TestPrepareLeavesAReadyMdThatHoldsTheRecallAlthoughTheAgentNeverCalledMemory`, `pkg/evidence` `TestAReadOfMemoryIsNotAReadOfTheTarget`, `pkg/mcpreg` `TestASaveKeepsWhatTheFormDoesNotCarry` / `TestAPersonsSaveTakesTheReadClassAway...` / `TestASaveCannotPutAnAddressOnAStdioServer`. The ones that need Postgres run on the box.
- `M5.1` role texts: seeded from `seed/agents/*/instructions.md` and `seed/shared/common.md`. `M5.2` names every acceptance line of the gates by test (the typed result is checked by the broker in `pkg/broker/result.go`; `refused_self_approval`; subtasks in `pkg/engine/subtasks.go`). `M5.3` is the git helper (`ops/git/gitsync.sh`, `pkg/gitsync`; needs `localhost/ao-tools-build:1` and podman; the hostile `.git` test has a control that proves its plant is live). `M5.4`: the gateway against an HTTPS target behind Basic (item: a TLS server of its own; root half `ci/box/M5.4.sh`: the real target copy's MCP, read tools only, credentials from the vault by environment name). `M5.5`: seccomp profile generation and its readiness row, stdio MCP by the image's labels (`images/tools/browser.Containerfile` is the layer under the build and review images, `:2`); the real tester runs are `ci/box/M5.5.sh` (section `browser` of `ci/real/M3real.sh`, a CI-only one-stage workflow `ci/real/browser-qa.json`, two pages in the wall stand-in).
- The target copy: the guinea-pig project's folder under `ci/fixtures/projects/` (or the owner's config) holds its reset script (`verify`, `snapshot`, `restore NAME`; the baseline name is recorded in the script's header). Reset before and after any run that writes to the copy; reads need none. The script refuses any other host (never the real site).
- The ask_owner soak fault: `H-ask` (a share of runs end by asking), `U-answer` (the owner answers in the Inbox after a think time), and a provider wait (exit 12) on a share of the runs woken by an answer. Knobs `ask-pct` and `resume-wait-pct` in `ci/engine/chaos/inject.go`; documented in `ci/engine/FAULTS.md`.
- Do not run `ops/sync.sh` (or `ops/gt.sh`, which syncs) while a job of yours runs from `/srv/ao_ci/src`: a real-model half run from there reads its script while it runs.

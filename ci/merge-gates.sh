#!/usr/bin/env bash
# The merge gates, run by Forgejo on every pull request (.forgejo/workflows/gates.yml) as the user ao_ci, from a checkout of the PR head. No merge happens here.
# Order: build bin/; every ci/gates/*.sh; gofmt on tracked .go outside vendor; the harness contract on a release-shaped copy; then, only when all of those are green, the suites the change needs:
# the steps ci/features/features.py makes for the PR head against its base (MERGE_GATES_BASE, default origin/main; the workflow fetches it): `fast` (go vet and go test of the touched Go packages and of every
# package that imports one, except through a _test.go file only) and the selected <feature>-backend/-ui suites. A suite's scripts follow ownership: they run when a path the feature owns changed (or its
# entry in ci/features.yaml), never because a package they test was only reached by imports or data reads: reach runs those packages' Go tests in `fast`. So the engine gate (the engine feature's change
# suite) runs when engine-backend is selected, which is a change to a path the engine owns, to its map entry, or to the CI rig. The steps run through ci/chain.sh in a clone with its own .git, under
# /srv/ao_ci/ci.lock (the chain takes it once), the first red stops the rest.
# A docs-only change runs the gates only. A base that cannot be found selects every suite.
# Output: one "RED <gate>" line per red gate or step, every part a gate or step did not run, then one summary line; exit 1 on any red, 3 when /srv has too little room for the engine suite.
# `ci/merge-gates.sh scripts` (.forgejo/workflows/card-scripts.yml, a card's request to next): build, then only the suite scripts the branch itself adds or changes (features.py card-steps), through the same chain;
# no gates, harness contract or Go tests. It prints the user it runs as and each script's result, on green their whole output (indented), and ends with the last lines of every script that is not green (the end of the log is what reaches the card).
# The job removes everything it makes (owner rule 2026-11-23: a job is done only when what it made is gone): one EXIT trap deletes the job's directory under MERGE_GATES_WORK (default
# TMPDIR, else /tmp): the logs (their tails are printed where a gate is red), the harness-contract copy, the suites' clone and a Go build cache of the job's own (GOCACHE here and
# AO_JOB_GOCACHE for ci/lib.sh, which pins the shared cache for every other caller). It runs on a green run, a red one, a refusal (exit 3) and a cancelled one (TERM, INT, HUP).
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
export PATH=/usr/local/lib/paranoia/go/bin:$PATH GOTOOLCHAIN=local GOPROXY=off
W=${MERGE_GATES_WORK:-${TMPDIR:-/tmp}}; mkdir -p "$W" || exit 2
# A job that was killed (KILL, a power loss) runs no trap: its directory names its owner, "<pid> <start time>", and the next job removes the ones whose owner is gone.
owner() { echo "$$ $(awk '{print $22}' /proc/$$/stat)"; }
# alive: the owner is running, or cannot be told (an empty or unreadable file is a job that is writing it): never remove on doubt. Only a readable "<pid> <start>" whose process is gone is stale.
alive() { local p t; [ -e "$1/owner" ] || return 1; read -r p t < "$1/owner" 2>/dev/null; [ -n "$p" ] && [ -n "$t" ] || return 0; [ "$(awk '{print $22}' /proc/$p/stat 2>/dev/null)" = "$t" ]; }
for d in "$W"/merge-job.* "$W"/nightly-job.*; do   # nightly-job.*: the nightly workflow (.forgejo/workflows/nightly.yml) makes its directory the same way and writes the same owner file
  [ -d "$d" ] || continue
  alive "$d" && continue
  [ ! -e "$d/owner" ] && [ -n "$(find "$d" -maxdepth 0 -mmin -5)" ] && continue   # no owner file yet: a job that is only starting, unless it is old
  chmod -R u+w "$d" 2>/dev/null; rm -rf "$d"; echo "merge-gates: removed the leftover of a job that did not finish: $d"
done
J=$(mktemp -d "$W"/merge-job.XXXXXX) || exit 2; owner > "$J/.owner.$$" && mv "$J/.owner.$$" "$J/owner"   # written whole, then renamed: never seen empty
cleanup() { chmod -R u+w "$J" 2>/dev/null; rm -rf "$J"; }   # the Go module cache is read-only
trap cleanup EXIT; trap 'exit 143' TERM INT HUP
L=$J/logs; mkdir "$L" "$J/gocache" "$J/gomod"
export GOCACHE=$J/gocache GOMODCACHE=$J/gomod AO_JOB_GOCACHE=$J/gocache
head=$(git rev-parse HEAD 2>/dev/null) || { echo "merge-gates: not a git checkout"; exit 2; }
bad=0
red() { echo "RED $*"; bad=$((bad + 1)); }   # the log paths named in a RED line are gone with the job: the tail printed after it is the evidence
tail_log() { fail_blocks "$1"; echo "---- last 40 lines of $1"; tail -n 40 "$1"; echo "----"; }   # gate logs hold no secrets: no gate prints the environment (grep of ci/gates, 2026-11-23)
# Every failure in the log, not only its tail (the tail of a 60-package `go test` is the package summary and hides the failing test's name, PR #124/#125, 2026-12-14): each `--- FAIL`, `panic:`, `FAIL<tab>pkg`
# and `FAIL` line with the indented lines (the test's output, a stack) after it, 60 lines at most per block; and each `FAIL  ` line of a browser test or a script (indented, that line alone: the lines after it are
# other checks); nothing when the log holds none.
fail_blocks() { local f; f=$(awk '/^[ \t]+FAIL  / {print; k=0; next} /^[ \t]*--- FAIL|^panic:|^FAIL(\t|$)/ {print; k=60; next} k>0 && /^[ \t]/ {print; k--; next} {k=0}' "$1")
  [ -z "$f" ] || { echo "---- failures in $1"; echo "$f"; }; }

build() { go build -trimpath -o bin/ ./cmd/... && go build -o bin/engd ./ci/engine/engd; }

# MIGRATION_SETTLED: a pull request to main brings migrations that are on next already, and no update gives them another number (ci/gates/migration-compat.sh)
run_gates() { local g; for g in ci/gates/*.sh; do MIGRATION_SETTLED=1 bash "$g" >"$L/$(basename "$g").log" 2>&1 || { red "$g"; tail_log "$L/$(basename "$g").log"; }; done; }

# ci/checks.sh holds gofmt and no ci/gates does (PR #68 drift, 2026-11-22)
gofmt_gate() { local u; u=$(gofmt -l $(git ls-files "*.go" ":!vendor")) || true; [ -z "$u" ] || red "gofmt: $u"; }

# The release proof runs the fake harness contract on the release copy (ci ops harness pkg bin) as ao_ci; passing = last line exactly the ALL PASS line and exit 0 (PR #63).
contract_gate() {
  local c rc; c=$J/hc; mkdir "$c"; cp -a ci ops harness pkg bin "$c/" && chmod -R a+rX "$c"
  bash "$c/ci/harness-contract/run.sh" "$c/harness/fake" >"$L/contract.log" 2>&1; rc=$?
  last=$(tail -n 1 "$L/contract.log"); [ "$last" = "ITEM RESULT: ALL PASS" ] && [ $rc = 0 ] || { red "harness contract (exit $rc)"; tail_log "$L/contract.log"; }
}

# The chaos smoke (ci/engine/chaos.sh:31) refuses under 25 GB free on /srv; this guard asks 27, a margin over that, and refuses up front, not after the ~50 min walk (PR #73: 23 GB, red at the end).
disk_guard() {
  local free; free=$(df --output=avail -BG /srv | tail -1 | tr -dc 0-9)
  [ "${free:-0}" -ge 27 ] || { echo "merge-gates: only ${free:-0} GB free on /srv, the engine suite needs 27 or more; free disk first"; exit 3; }
}

# The steps the change needs (features.py steps): the selector's own gate steps (g-*) and harness-contract are what this script ran above, with its logs, so they are dropped here.
selected_steps() { python3 -I ci/features/features.py steps "${MERGE_GATES_BASE:-origin/main}" | grep -vE '^(g-|harness-contract\|)'; }

# A clone with its own .git at the head (features-map and integrity read git; a worktree's .git is only a pointer), run by ci/chain.sh from there: the chain takes ci/lock.sh once for all its steps,
# runs each with its own ceiling, logs and done file under CHAIN_DATA (in this job's directory, removed with it), and skips every step after the first red. Its steps run in the Go environment of
# ci/chain.sh with this job's Go cache (AO_JOB_GOCACHE). Foreground: this job runs in the runner's service, where chain.sh runs in place; started from a login it would detach, and that is a red here.
chain_gate() {
  local sf=$1 g=$J/eg n done_f line step; n=$(basename "$J"); done_f=$J/chain/chain-$n/done; mkdir "$g" "$J/chain"
  git clone -q --no-local "$PWD" "$g/src" && git -C "$g/src" checkout -q --detach "$head" && [ "$(git -C "$g/src" rev-parse HEAD)" = "$head" ] && echo "$head" > "$g/src/REVISION" \
    || { red "clone of the head"; return; }
  CHAIN_DATA=$J/chain bash "$g/src/ci/chain.sh" "$n" "$g/src" "$sf" >"$L/chain.log" 2>&1
  [ -f "$done_f" ] || { red "chain (no done file: it did not run in the foreground)"; tail_log "$L/chain.log"; return; }
  while IFS= read -r line; do
    case $line in
      *" SKIPPED after "*) ;;
      STOPPED*) red "chain: $line";;
      *" rc="*" RED "*) step=${line%% *}; red "$step"; tail_log "$J/chain/chain-$n/$step.log";;
    esac
  done < "$done_f"
  # every step must have its OK line (or be skipped after a red, which has its own RED line): a BAD-STEPFILE line or a step with no line at all is red, never a pass
  while IFS='|' read -r step _; do
    case $step in ""|\#*) continue;; esac
    line=$(grep -m1 "^$step " "$done_f")
    case $line in *" rc=0 OK "*|*" SKIPPED after "*|*" RED "*) ;; *) red "$step (no OK line from the chain: ${line:-none})";; esac
  done < "$sf"
  ran=$(awk '{print $1}' "$done_f" | tr '\n' ' ')
}

# Every part a gate or a step said it did not run (ci/lib.sh skip, ci/features/run.sh): a green verdict never hides one. Before cleanup removes the logs.
not_run() { local f; for f in "$L"/*.log "$J"/chain/*/*.log; do [ ! -f "$f" ] || sed -nE "s/^(NOT RUN  |PART .* NOT RUN).*/merge-gates: $(basename "$f" .log): &/p" "$f"; done | awk '!seen[$0]++'; }
summary() {
  [ -z "$scripts" ] || script_results
  not_run
  [ -z "$scripts" ] || script_ends
  [ $bad = 0 ] || { echo "merge-gates: $bad gate(s) red on $head"; exit 1; }
  [ -z "$scripts" ] || { echo "card-scripts: green on $head"; exit 0; }
  echo "merge-gates: all gates green on $head${ran:+ (suites: ${ran% })}"; exit 0
}

script_results() {
  local f; [ $bad != 0 ] || for f in "$J"/chain/*/*.log; do [ ! -f "$f" ] || sed 's/^/    | /' "$f"; done   # green: what the scripts showed (a red step's log is printed where it fails)
  for f in "$J"/chain/*/*.log; do [ ! -f "$f" ] || sed -n 's/^PART ci\/features\//card-scripts: &/p' "$f"; done
  for f in "$J"/chain/*/done; do [ ! -f "$f" ] || sed -n 's/^\([^ ]*\) SKIPPED after \(.*\) red$/card-scripts: \1 did not run: \2 is red/p' "$f"; done
}

# The last lines of every script that did not end green, last in the log and short enough together for what the card is shown (the connector keeps 100 lines, 8000 characters): each script gets its share,
# so one script's long output never pushes out another's. A script with a header and no PART line (the step was stopped or timed out) counts as not green.
script_ends() {
  local d=$J/ends f k; mkdir "$d"
  for f in "$J"/chain/*/*.log; do
    [ -f "$f" ] || continue
    awk -v d="$d" -v id="$(basename "$f" .log)" '
      function out(   i, o) { o = d "/" id "." ++k; print s > o; for (i = 1; i <= n; i++) print b[i] > o; close(o) }
      /^== ci\/features\/[^ ]+ [0-9][0-9][0-9][0-9]-/ { s = $2; n = 0; next }
      s != "" && $1 == "PART" && $2 == s { if ($3 == "RED") out(); s = ""; next }
      s != "" { b[++n] = $0 }
      END { if (s != "") out() }' "$f"
  done
  k=$(find "$d" -type f | wc -l); [ "$k" -gt 0 ] || return 0
  for f in "$d"/*; do
    echo "---- not green: $(head -n 1 "$f"), the end of its output"
    tail -n +2 "$f" | cut -c1-200 | tail -n $((80 / k > 0 ? 80 / k : 1)) | tail -c $((6500 / k))
  done
}

card_scripts() {
  echo "card-scripts: runner user $(id -un)"
  python3 -I ci/features/features.py card-steps "${MERGE_GATES_BASE:-origin/next}" >"$J/steps" || { red "selector (ci/features/features.py card-steps)"; summary; }
  sed -n 's/^# /card-scripts: /p' "$J/steps"
  grep -qv '^#' "$J/steps" || { echo "card-scripts: nothing to run: this branch adds or changes no suite script"; exit 0; }
  build >"$L/build.log" 2>&1 || { red "build"; tail_log "$L/build.log"; summary; }
  grep -q 'engine-gate\.sh' "$J/steps" && disk_guard
  chain_gate "$J/steps"
  summary
}

ran= scripts=
[ "${1:-}" != scripts ] || { scripts=1; card_scripts; }
build >"$L/build.log" 2>&1 || { red "build"; tail_log "$L/build.log"; summary; }
run_gates; gofmt_gate; contract_gate
if [ $bad != 0 ]; then echo "merge-gates: the suites are skipped (they would only repeat the red above)"; summary; fi
selected_steps >"$J/steps" || { red "selector (ci/features/features.py steps)"; summary; }
sed -n 2p "$J/steps"
if grep -qv '^#' "$J/steps"; then
  grep -q '^engine-backend|' "$J/steps" && disk_guard
  chain_gate "$J/steps"
else echo "merge-gates: no suite selected: the gates above are all this change needs"; fi
summary

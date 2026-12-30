#!/usr/bin/env bash
# ci/merge-gates.sh must fail on a red gate or step and pass on a clean tree. The runs use a small fixture repository with its own copy of the script, stand-ins for the harness contract, for the selector
# (ci/features/features.py: it prints the steps in $T/steps) and for ci/chain.sh (runs each step with bash, writes the done file, stops at the first red). The fixture holds one passing gate.
#   red    an unformatted .go file       -> exit 1, "RED gofmt", the suites named as skipped
#   red    a gate script that exits 1    -> exit 1, "RED ci/gates/bad.sh"
#   red    a selected step that exits 1  -> exit 1, "RED fast", its failing tests' names and output (also when passing packages follow them; a browser test's FAIL line too), its log tail, the step after it not run
#   green  a clean tree                  -> exit 0, "all gates green"; with steps selected, they are named; with none, "no suite selected"
# What features.py itself selects for a change is ci/gates/selection-selftest.sh, a quick gate.
# After every run, red or green, nothing the script made is left in its TMPDIR (logs, clones, the job's Go cache: owner rule 2026-11-23), the gates ran on the job's own Go cache (AO_JOB_GOCACHE,
# GOCACHE), and a run that is cancelled (TERM) while a gate runs leaves nothing either.
set -euo pipefail; cd "$(dirname "$0")/../.."
unset $(git rev-parse --local-env-vars)   # a gate run from a git hook has GIT_DIR set; the fixture repository must not inherit it (ci/gates/scratch-repo-env.sh)
src=$PWD; T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
mkdir "$T/repo" "$T/tmp"; cd "$T/repo"; git init -q -b main . && git config user.email t@t && git config user.name t
mkdir -p cmd/x ci/engine/engd ci/gates ci/harness-contract ci/features ops harness/fake pkg
printf 'module fixture\n\ngo 1.21\n' > go.mod
printf 'package main\n\nfunc main() {}\n' | tee cmd/x/main.go > ci/engine/engd/main.go
printf '#!/bin/sh\n[ -d "$AO_JOB_GOCACHE" ] && [ "$GOCACHE" = "$AO_JOB_GOCACHE" ] && echo "$GOCACHE" >> "$SEEN_CACHE"\nexit 0\n' > ci/gates/ok.sh
printf '#!/bin/sh\n[ "${MIGRATION_SETTLED:-}" = 1 ] || { echo "the gates were not told that the migration numbers are settled"; exit 1; }\n' > ci/gates/settled.sh
printf '#!/bin/sh\necho "ITEM RESULT: ALL PASS"\n' > ci/harness-contract/run.sh
touch ops/.keep harness/fake/.keep pkg/.keep; cp "$src/ci/merge-gates.sh" ci/merge-gates.sh
printf 'import os\nprint(open(os.environ["FIXTURE_STEPS"]).read(), end="")\n' > ci/features/features.py   # the steps file of the test, not the repository's map
printf '#!/bin/bash\n# stand-in for ci/chain.sh NAME TREE STEPFILE: the real one is the box'"'"'s (lock, units); this runs the steps and writes the same done file\nD=$CHAIN_DATA/chain-$1; mkdir -p "$D"; : > "$D/done"; red=\nwhile IFS="|" read -r n s e c; do case $n in ""|\#*) continue;; esac\n  [ -n "$red" ] && { echo "$n SKIPPED after $red red" >> "$D/done"; continue; }\n  [ "$n" = "${FIXTURE_DROP:-}" ] && continue; [ "$e" = pass ] || { echo "$n rc=0 BAD-STEPFILE (expect \x27$e\x27)" >> "$D/done"; continue; }\n  ( cd "$2" && bash -c "$c" ) > "$D/$n.log" 2>&1; rc=$?; [ $rc = 0 ] && v=OK || { v=RED; red=$n; }; echo "$n rc=$rc $v | x" >> "$D/done"\ndone < "$3"\n' > ci/chain.sh
git add -A && git commit -q -m base
export FIXTURE_STEPS=$T/steps; printf '# 1 files changed: none\n' > "$T/steps"
run() { MERGE_GATES_WORK=$T/tmp TMPDIR=$T/tmp SEEN_CACHE=$T/seen bash ci/merge-gates.sh 2>&1; }
left() { find "$T/tmp" -mindepth 1 | head -5; }   # what a finished run left in its TMPDIR
want() { # name rc pattern
  local out rc=0; out=$(run) || rc=$?
  [ "$rc" = "$2" ] && grep -q -- "$3" <<<"$out" || { echo "FAIL merge-gates-selftest ($1): exit $rc, wanted $2 with '$3'"; sed 's/^/      /' <<<"$out" | tail -15; exit 1; }
  [ -z "$(left)" ] || { echo "FAIL merge-gates-selftest ($1): the run left files behind:"; left | sed 's/^/      /'; exit 1; }
  echo "ok   merge-gates-selftest: $1 -> exit $rc, nothing left, $(grep -m1 -- "$3" <<<"$out" | cut -c1-90)"
}
printf 'package main\nfunc  helper( ) {}\n' > cmd/x/ugly.go; git add -A
want "one gofmt violation" 1 '^RED gofmt'
want "the suites are skipped when red" 1 'suites are skipped'
git rm -q -f cmd/x/ugly.go; printf '#!/bin/sh\necho BADGATE-TAIL-MARKER\nexit 1\n' > ci/gates/bad.sh; git add -A
want "a gate exits 1" 1 '^RED ci/gates/bad.sh'
want "the red gate's log tail is printed" 1 '^BADGATE-TAIL-MARKER'
git rm -q -f ci/gates/bad.sh
want "a clean tree, no suite selected" 0 'no suite selected'
printf '# 2 files changed: fast two\nfast|60|pass|echo FAST-TAIL-MARKER; exit 1\ntwo|60|pass|echo SHOULD-NOT-RUN\n' > "$T/steps"
want "a selected step exits 1" 1 '^RED fast$'
want "its log tail is printed" 1 '^FAST-TAIL-MARKER'
[ "$(run | grep -c SHOULD-NOT-RUN)" = 0 ] || { echo "FAIL merge-gates-selftest: a step after a red one ran"; exit 1; }
# the failing test's name and output are in the job log even when 60 lines of passing packages follow it (the tail alone hid them, PR #124/#125)
printf '# 1 files changed: fast\nfast|60|pass|printf "%%s\\n" "--- FAIL: TestHidden (0.1s)" "    hidden_test.go:9: HIDDEN-REASON" "FAIL" "FAIL\\tfixture/pkg/ops\\t2.0s"; seq 1 60 | sed "s/^/ok  \\tfixture\\/p/"; exit 1\n' > "$T/steps"
want "a red step's failing test name is printed" 1 '^--- FAIL: TestHidden'
want "a red step's failing test output is printed" 1 'HIDDEN-REASON'
want "a red step's failing package line is printed" 1 'FAIL.*fixture/pkg/ops'
# a browser test's own FAIL line, far above the tail, is printed too, and only that line (2026-12-23: three pages too wide, and the log showed 40 passes)
printf '# 1 files changed: cards-ui\ncards-ui|60|pass|echo "      FAIL  390px /health: HIDDEN-PAGE"; seq 1 60 | sed "s/^/      PASS  page /"; exit 1\n' > "$T/steps"
want "a browser test's failing line is printed" 1 '^      FAIL  390px /health: HIDDEN-PAGE'
[ "$(run | grep -c 'PASS  page 1$')" = 0 ] || { echo "FAIL merge-gates-selftest: the passes after a browser test's failing line are printed with it"; exit 1; }
printf '# 1 files changed: odd\nodd|60|weird|true\n' > "$T/steps"
want "a step with a bad expect field (BAD-STEPFILE) is red" 1 '^RED odd '
printf '# 1 files changed: lost\nlost|60|pass|true\n' > "$T/steps"
FIXTURE_DROP=lost want "a step the chain left no line for is red" 1 '^RED lost'
printf '# 2 files changed: fast two\nfast|60|pass|true\ntwo|60|pass|true\n' > "$T/steps"
want "selected steps pass" 0 'all gates green on .* (suites: fast two)'
printf '# 1 files changed: part\npart|60|pass|echo "PART ci/features/x/y.sh NOT RUN in part: NOT RUN: ci/box/M9.sh"\n' > "$T/steps"
want "a part a green step did not run is named" 0 '^merge-gates: part: PART ci/features/x/y.sh NOT RUN'
printf '# 2 files changed: fast two\nfast|60|pass|true\ntwo|60|pass|true\n' > "$T/steps"
[ -s "$T/seen" ] && grep -q "^$T/tmp/" "$T/seen" || { echo "FAIL merge-gates-selftest: the gates did not run on the job's own Go cache: $(cat "$T/seen" 2>/dev/null)"; exit 1; }
echo "ok   merge-gates-selftest: the gates ran on the job's own Go cache"
# a cancelled job (the workflow's cancel-in-progress): TERM to the script alone while a gate runs. The script exits when that gate ends (bash runs its trap then), and leaves nothing.
printf '#!/bin/sh\nexec sleep 3\n' > ci/gates/slow.sh; git add -A
gate_running() { for _ in $(seq 600); do pgrep -P "$1" sleep >/dev/null && return 0; sleep 0.1; done; return 1; }
MERGE_GATES_WORK=$T/tmp TMPDIR=$T/tmp bash ci/merge-gates.sh >/dev/null 2>&1 & pid=$!
gate_running "$pid" || { echo "FAIL merge-gates-selftest (cancelled run): the slow gate never started"; exit 1; }
kill -TERM "$pid"; wait "$pid" 2>/dev/null || true
[ -z "$(left)" ] || { echo "FAIL merge-gates-selftest (cancelled run): files left behind:"; left | sed 's/^/      /'; exit 1; }
echo "ok   merge-gates-selftest: a cancelled run leaves nothing"
# a killed job (KILL: no trap runs) leaves its directory; the next job removes it
MERGE_GATES_WORK=$T/tmp TMPDIR=$T/tmp bash ci/merge-gates.sh >/dev/null 2>&1 & pid=$!
gate_running "$pid" || { echo "FAIL merge-gates-selftest (killed run): the slow gate never started"; exit 1; }
sl=$(pgrep -P "$pid" sleep | head -1); kill -KILL "$pid"; wait "$pid" 2>/dev/null || true; kill -KILL "$sl" 2>/dev/null || true
[ -n "$(left)" ] || { echo "FAIL merge-gates-selftest (killed run): expected a leftover to prove the next run removes it"; exit 1; }
git rm -q -f ci/gates/slow.sh
want "the next run removes the leftover of a killed one" 0 'removed the leftover of a job'
echo "ok   merge-gates-selftest: a killed job's leftover is removed by the next run"
# a job whose owner file is empty (being written by a job that shares the work dir) is live on doubt: never removed
mkdir "$T/tmp/merge-job.DOUBT" && : > "$T/tmp/merge-job.DOUBT/owner"
run >/dev/null || true
[ -d "$T/tmp/merge-job.DOUBT" ] || { echo "FAIL merge-gates-selftest: a job directory with an empty owner file was removed"; exit 1; }
rm -rf "$T/tmp/merge-job.DOUBT"
echo "ok   merge-gates-selftest: an empty owner file is never removed on doubt"
# a SIGKILLed nightly (.forgejo/workflows/nightly.yml) leaves nightly-job.*: its directory and Go cache are swept like a merge job's, when its owner is gone
mkdir "$T/tmp/nightly-job.OLD" && echo "999999 1" > "$T/tmp/nightly-job.OLD/owner"
run >/dev/null || true
[ ! -d "$T/tmp/nightly-job.OLD" ] || { echo "FAIL merge-gates-selftest: the leftover of a killed nightly was not swept"; exit 1; }
echo "ok   merge-gates-selftest: the leftover of a killed nightly is swept"
# a card's own check (ci/merge-gates.sh scripts, .forgejo/workflows/card-scripts.yml): no gates; green, red, nothing to run and cancelled leave nothing
printf '#!/bin/sh\nexit 1\n' > ci/gates/bad.sh; git add -A   # a red gate: this mode runs none
MODE=scripts
run() { MERGE_GATES_WORK=$T/tmp TMPDIR=$T/tmp SEEN_CACHE=$T/seen bash ci/merge-gates.sh $MODE 2>&1; }
printf '# the steps\ncard|60|pass|echo GREEN-SCRIPT-OUTPUT; echo "PART ci/features/x/y.sh GREEN"\n' > "$T/steps"
want "scripts only, green: the script's own output is printed" 0 '^    | GREEN-SCRIPT-OUTPUT'
want "scripts only, green: the script's result is printed" 0 '^card-scripts: PART ci/features/x/y.sh GREEN'
want "scripts only: the runner's user is printed" 0 "^card-scripts: runner user $(id -un)"
printf '# the steps\ncard|60|pass|echo "== ci/features/x/y.sh 2026-01-01T00:00:00Z"; echo RED-SCRIPT-END; echo "PART ci/features/x/y.sh RED"; exit 1\n' > "$T/steps"
want "scripts only, red: the script's end comes last" 1 '^---- not green: ci/features/x/y.sh'
printf '# the steps\n# ci/features/x/lib/z.sh changed: LIB-NOTE\n' > "$T/steps"
want "scripts only, no script: green, with the note on a lib file" 0 'nothing to run'
want "the note on a lib file is printed" 0 'LIB-NOTE'
printf '# the steps\ncard|60|pass|touch %s/started; sleep 3\n' "$T" > "$T/steps"
MERGE_GATES_WORK=$T/tmp TMPDIR=$T/tmp bash ci/merge-gates.sh scripts >/dev/null 2>&1 & pid=$!
for _ in $(seq 600); do [ -e "$T/started" ] && break; sleep 0.1; done
[ -e "$T/started" ] || { echo "FAIL merge-gates-selftest (cancelled scripts run): the step never started"; exit 1; }
kill -TERM "$pid"; wait "$pid" 2>/dev/null || true
[ -z "$(left)" ] || { echo "FAIL merge-gates-selftest (cancelled scripts run): files left behind:"; left | sed 's/^/      /'; exit 1; }
echo "ok   merge-gates-selftest: a cancelled scripts run leaves nothing"

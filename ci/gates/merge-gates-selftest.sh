#!/usr/bin/env bash
# ci/merge-gates.sh must fail on a red gate or step and pass on a clean tree. The runs use a small fixture repository with its own copy of the script, stand-ins for the harness contract, for the selector
# (ci/features/features.py: it prints the steps in $T/steps) and for ci/chain.sh (runs each step with bash, writes the done file, stops at the first red). The fixture holds one passing gate.
#   red    an unformatted .go file       -> exit 1, "RED gofmt", the suites named as skipped
#   red    a gate script that exits 1    -> exit 1, "RED ci/gates/bad.sh"
#   red    a selected step that exits 1  -> exit 1, "RED fast", its failing tests' names and output (also when passing packages follow them; a browser test's FAIL line too), its log tail, the step after it not run
#   green  a clean tree                  -> exit 0, "all gates green"; with steps selected, they are named; with none, "no suite selected"
# The last part is features.py itself, on synthetic file lists in the real tree (what a change selects).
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
# What a change selects (ci/features/features.py steps --files, the real tree and its Go import graph; synthetic file lists, no git):
#   (a) a web/screens/setup/*.go-only change selects no engine suite   (b) a pkg/store change reaches pkg/engine: the engine's Go packages in fast, not the engine's scripted suite
#   (c) a docs-only change selects no suite and no fast                (d) no step of any list runs `./...`
#   (g) a map edit selects the suites whose entry changed (old and new map)  (h) a test-only import stops at the importer  (i) a literal that only prefixes a path is no data read
#   (j) reach selects Go tests only; a suite's scripts run on a path the feature owns
cd "$src"
plan() { python3 -I ci/features/features.py steps --files "$@"; }
no_all() { ! grep -qE '(^|[ |])\./\.\.\.($|[ ])' <<<"$1"; }
fail() { echo "FAIL merge-gates-selftest (selection: $1)"; exit 1; }
p=$(plan web/screens/setup/projects.go web/screens/setup/mcp.go) || fail "steps failed on a setup-only list"
! grep -q '^engine-backend|' <<<"$p" && grep -q '^fast|' <<<"$p" && ! grep -q 'go test .*\./pkg/engine' <<<"$p" || fail "(a) a setup-only change selected the engine"
echo "ok   merge-gates-selftest: (a) a web/screens/setup change selects no engine suite"
q=$(plan pkg/store/x.go) || fail "steps failed on a pkg/store list"
! grep -q '^engine-backend|' <<<"$q" && grep -q '^fast|.*go test .*\./pkg/engine' <<<"$q" || fail "(b) a pkg/store change did not reach the engine's Go tests only"
echo "ok   merge-gates-selftest: (b) a pkg/store change runs the engine's Go tests in fast (reverse imports), not its scripted suite"
d=$(plan docs/a.md README.md) || fail "steps failed on a docs list"
! grep -qE '^(fast|[a-z]+-(backend|ui))\|' <<<"$d" || fail "(c) a docs-only change selected a suite"
echo "ok   merge-gates-selftest: (c) a docs-only change selects no suite"
# (e) tests read files outside their package: a changed file under a path a package's Go files name ("../../seed") selects that package
e=$(plan seed/base.json) || fail "steps failed on a seed list"
grep -q '^fast|.*go test .*\./pkg/engine' <<<"$e" && grep -q '^fast|.*go test .*\./pkg/store' <<<"$e" || fail "(e) seed/base.json did not select the Go tests of pkg/store and the engine"
h=$(plan harness/lib/common.sh) || fail "steps failed on a harness list"
grep -q '^fast|.*go test .*\./cmd/ao' <<<"$h" || fail "(e) harness/lib/common.sh did not select cmd/ao"
echo "ok   merge-gates-selftest: (e) a file a package's tests read (seed/, harness/lib/) selects that package"
# (f) the CI rig itself selects every suite, like go.mod
for r in ci/features/features.py ci/features/run.sh ci/chain.sh ci/lib.sh ci/stack ci/lock.sh ci/merge-gates.sh ci/run.sh ci/pw/lib.js ci/pw/run.sh ci/liveguard.sh; do
  g=$(plan "$r") || fail "steps failed on $r"
  grep -q '^engine-backend|' <<<"$g" && grep -q '^cards-ui|' <<<"$g" || fail "(f) a change to $r did not select every suite"
done
echo "ok   merge-gates-selftest: (f) a change to the CI rig selects every suite"
# (f1) a UI test is not the rig: it selects its own suite (its feature in ci/features.yaml), not every one; ci/pw/** stays in the fence
g=$(plan ci/pw/t_board.js) || fail "steps failed on ci/pw/t_board.js"
grep -q '^cards-ui|' <<<"$g" && ! grep -q '^engine-backend|' <<<"$g" && ! grep -q '^[a-z-]*-ui|' <<<"$(grep -v '^cards-ui|' <<<"$g")" || fail "(f1) ci/pw/t_board.js did not select the cards suites only: $(cut -d'|' -f1 <<<"$g" | tr '\n' ' ')"
grep -q 'ci/pw/\*\*' ops/forgejo/repo.sh || fail "(f1) ci/pw/** left the fence"
echo "ok   merge-gates-selftest: (f1) a UI test selects its own suite; ci/pw/** is still fenced"
# (f2) one source: the rig is the fence's ci/ paths (ops/forgejo/repo.sh FJ_FENCE) minus the gates, the root halves and the real-model proofs; a path added to the fence is in the rig with no second edit
fx=$(mktemp -d); mkdir -p "$fx/ops/forgejo"; sed 's#ci/lock.sh;#ci/lock.sh;ci/newrig.sh;#' ops/forgejo/repo.sh > "$fx/ops/forgejo/repo.sh"
n=$(FENCE_FILE=$fx/ops/forgejo/repo.sh python3 -I ci/features/features.py steps --files ci/newrig.sh); grep -q '^cards-ui|' <<<"$n" || { rm -rf "$fx"; fail "(f2) a fence path under ci/ is not in the rig"; }
rm -rf "$fx"
echo "ok   merge-gates-selftest: (f2) the rig is read from the fence in ops/forgejo/repo.sh"
# (g) ci/features.yaml and the suite scripts are no rig: a script selects its own suite (the map owns it); a map edit selects the suites whose entry changed, old map and new map (--old-map)
sc=$(plan ci/features/engine/engine-gate.sh) || fail "steps failed on a suite script"
grep -q '^engine-backend|' <<<"$sc" && ! grep -q '^cards-ui|' <<<"$sc" && ! grep -q '^runs-backend|' <<<"$sc" || fail "(g) a suite script did not select its own suite only: $(cut -d'|' -f1 <<<"$sc" | grep -v '^g-' | tr '\n' ' ')"
om=$(mktemp); trap 'rm -rf "$T" "$om"' EXIT
plan_old() { python3 -I ci/features/features.py steps --old-map "$om" --files "$@"; }
suites() { grep -E '^[a-z]+-(backend|ui)\|' <<<"$1" | cut -d'|' -f1 | tr '\n' ' '; }
sed 's#pkg/naive/, ##' ci/features.yaml > "$om"; cmp -s "$om" ci/features.yaml && fail "(g) the fixture map did not differ"
m=$(plan_old ci/features.yaml) || fail "steps failed on a map edit"
[ "$(suites "$m")" = "engine-backend " ] || fail "(g) a map edit of one entry selected: $(suites "$m")"
{ cat ci/features.yaml; echo '# one more comment'; } > "$om"
m=$(plan_old ci/features.yaml) || fail "steps failed on a comment edit"
[ -z "$(suites "$m")" ] && ! grep -q '^fast|' <<<"$m" || fail "(g) a comment-only map edit selected: $(suites "$m")"
m=$(plan ci/features.yaml) || fail "steps failed on a map edit with no old map"
grep -q '^cards-ui|' <<<"$m" && grep -q '^engine-backend|' <<<"$m" || fail "(g) a map edit with no old map did not select every suite"
echo "ok   merge-gates-selftest: (g) a suite script selects its suite; a map edit selects the suites whose entry changed (old and new), a comment none, no old map every suite"
# (h) a package only a _test.go file imports (pkg/store imports pkg/wfbind in its tests): its importer's Go tests run, the importer's dependents do not
t=$(plan pkg/wfbind/x.go) || fail "steps failed on pkg/wfbind"
grep -q '^fast|.*go test .*\./pkg/store' <<<"$t" && ! grep -q '^fast|.*go test .*\./pkg/engine' <<<"$t" && ! grep -q '^engine-backend|' <<<"$t" || fail "(h) a test-only import reached past its importer"
echo "ok   merge-gates-selftest: (h) a test-only import selects the importer's Go tests, not its dependents"
# (i) agentfs's test builds "../../"+name for a symlink target in a temp dir: a literal only a prefix names no repo path, so a pkg/ edit does not touch pkg/agentfs
python3 -I -c "import sys; sys.path.insert(0, 'ci/features'); import features; r = features.go_graph()[2]; sys.exit(1 if 'pkg' in r else 0)" || fail "(i) a literal that only prefixes a path made pkg/ a data path (every pkg/ edit touched pkg/agentfs)"
echo "ok   merge-gates-selftest: (i) a literal that only prefixes a path is no data read"
# (j) the scripted proof follows ownership: a path the engine owns selects it, a reached package only its Go tests (fast)
o=$(plan pkg/engine/x.go) || fail "steps failed on pkg/engine"
grep -q '^engine-backend|' <<<"$o" || fail "(j) a path the engine owns did not select its suite"
for r in pkg/domain/projects/x.go connectors/forgejo/connector/x.go; do
  o=$(plan "$r") || fail "steps failed on $r"
  ! grep -q '^engine-backend|' <<<"$o" || fail "(j) $r (reached, not owned) selected the engine's scripted suite"
done
echo "ok   merge-gates-selftest: (j) reach runs Go tests only; the engine's scripts run on a path the engine owns"
# (k) a literal that names a directory before a `+` is a data read ("../../harness/" + h + "/run"); only a literal of nothing but ../ segments is a prefix
k=$(plan harness/pi/run) || fail "steps failed on harness/pi/run"
grep -q '^fast|.*go test .*\./cmd/ao' <<<"$k" || fail "(k) harness/pi/run did not put ./cmd/ao in fast"
k=$(plan pkg/connector/testdata/forgejo/branch.json) || fail "steps failed on a testdata list"
grep -q '^fast|.*go test .*\./pkg/connector/forgejo' <<<"$k" || fail "(k) pkg/connector/testdata/forgejo/branch.json did not put ./pkg/connector/forgejo in fast"
echo "ok   merge-gates-selftest: (k) a literal naming a directory before a + is still a data read"
# (l) a copy of the tree with the selector under test, to edit its map and its history
cl=$(mktemp -d); trap 'rm -rf "$T" "$om" "$cl"' EXIT
git clone -q --no-hardlinks "$src" "$cl/t" 2>/dev/null; cp ci/features/features.py "$cl/t/ci/features/features.py"; cp ci/features.yaml "$cl/real.yaml"
( cd "$cl/t" && git config user.email t@t && git config user.name t && git commit -q --allow-empty -am base )
cplan() { ( cd "$cl/t" && python3 -I ci/features/features.py steps --old-map "$cl/real.yaml" --files "$@" ); }
# (l1) ownership is read under the old and the new map: a path the new map makes not_code, or hands to another feature, still selects the old owner
sed -i 's#^not_code: \[#not_code: [pkg/engine/move.go, #' "$cl/t/ci/features.yaml"
l=$(cplan ci/features.yaml pkg/engine/move.go) || fail "steps failed (l1)"
grep -q '^engine-backend|' <<<"$l" || fail "(l1) a path made not_code selected: $(suites "$l")"
( cd "$cl/t" && git checkout -q ci/features.yaml ); sed -i '/^  deputy:/,/^    backend:/ s#^    code: \[#    code: [pkg/engine/move.go, #' "$cl/t/ci/features.yaml"
l=$(cplan ci/features.yaml pkg/engine/move.go) || fail "steps failed (l2)"
grep -q '^engine-backend|' <<<"$l" && grep -q '^deputy-backend|' <<<"$l" || fail "(l2) a path moved to deputy selected: $(suites "$l")"
( cd "$cl/t" && git checkout -q ci/features.yaml )
echo "ok   merge-gates-selftest: (l) ownership is read under the old and the new map (not_code and a move)"
# (m) a rename keeps the old path: moving a path out of its feature selects what it selected
( cd "$cl/t" && git mv migrations/0747_baseline.sql docs/moved_baseline.sql && git commit -q -m mv )
m=$( cd "$cl/t" && python3 -I ci/features/features.py select HEAD~1 ) || fail "select failed (m)"
grep -q '^engine-backend' <<<"$m" || fail "(m) a moved migration selected: $(tr '\n' ' ' <<<"$m")"
( cd "$cl/t" && git reset -q --hard HEAD~1 )
echo "ok   merge-gates-selftest: (m) a renamed path still selects what its old path selected"
# (n) a rig file stays rig whatever the map names: ci/chain.sh as a file entry of a feature still selects every suite
sed -i '/^  deputy:/,/^    backend:/ s#^    code: \[#    code: [ci/chain.sh, #' "$cl/t/ci/features.yaml"
n=$(cd "$cl/t" && python3 -I ci/features/features.py steps --files ci/chain.sh) || fail "steps failed (n)"
grep -q '^cards-ui|' <<<"$n" && grep -q '^engine-backend|' <<<"$n" || fail "(n) a rig file named by the map left the rig"
( cd "$cl/t" && git checkout -q ci/features.yaml )
echo "ok   merge-gates-selftest: (n) a rig file named by the map is still rig"
for x in "$p" "$q" "$d" "$e" "$h" "$(plan go.mod)"; do no_all "$x" || fail "(d) a step runs ./..."; done
echo "ok   merge-gates-selftest: (d) no step runs ./..."

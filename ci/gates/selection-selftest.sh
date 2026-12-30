#!/usr/bin/env bash
# What a change selects, on synthetic file lists in the real tree. A quick gate: a card learns a fault here before its pull request. The lines keep the name they had in merge-gates-selftest.
set -euo pipefail; cd "$(dirname "$0")/../.."
unset $(git rev-parse --local-env-vars)   # a gate run from a git hook has GIT_DIR set; the clone made here must not inherit it (ci/gates/scratch-repo-env.sh)
src=$PWD; T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
# What a change selects (ci/features/features.py steps --files, the real tree and its Go import graph; synthetic file lists, no git):
#   (a) a web/screens/setup/*.go-only change selects no engine suite   (b) a pkg/store change reaches pkg/engine: the engine's Go packages in fast, not the engine's scripted suite
#   (c) a docs-only change selects no suite and no fast                (d) no step of any list runs `./...`
#   (g) a map edit selects the suites whose entry changed (old and new map)  (h) a test-only import stops at the importer  (i) a literal that only prefixes a path is no data read
#   (j) reach selects Go tests only; a suite's scripts run on a path the feature owns
plan() { python3 -I ci/features/features.py steps --files "$@"; }
no_all() { ! grep -qE '(^|[ |])\./\.\.\.($|[ ])' <<<"$1"; }
fail() { echo "FAIL merge-gates-selftest (selection: $1)"; exit 1; }
p=$(plan web/screens/setup/projects.go web/screens/setup/mcp.go) || fail "steps failed on a setup-only list"
# the engine's tests import no deputy-owner package: with one, a web/screens/setup change (the deputy's screens) would run the engine
deps=$(go list -deps -test ./pkg/engine) || fail "(a) go list failed on pkg/engine"
! grep -q '^agent_orchestrator/pkg/deputy' <<<"$deps" || fail "(a) pkg/engine or its tests import a deputy-owner package: $(grep -m3 '^agent_orchestrator/pkg/deputy' <<<"$deps" | tr '\n' ' ')"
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
sed '/- pkg\/naive\/$/d' ci/features.yaml > "$om"; cmp -s "$om" ci/features.yaml && fail "(g) the fixture map did not differ"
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
sed -i 's#^not_code:$#&\n  - pkg/engine/move.go#' "$cl/t/ci/features.yaml"
l=$(cplan ci/features.yaml pkg/engine/move.go) || fail "steps failed (l1)"
grep -q '^engine-backend|' <<<"$l" || fail "(l1) a path made not_code selected: $(suites "$l")"
( cd "$cl/t" && git checkout -q ci/features.yaml ); sed -i '/^  deputy:/,/^    backend:/ s#^    code:$#&\n      - pkg/engine/move.go#' "$cl/t/ci/features.yaml"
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
sed -i '/^  deputy:/,/^    backend:/ s#^    code:$#&\n      - ci/chain.sh#' "$cl/t/ci/features.yaml"
n=$(cd "$cl/t" && python3 -I ci/features/features.py steps --files ci/chain.sh) || fail "steps failed (n)"
grep -q '^cards-ui|' <<<"$n" && grep -q '^engine-backend|' <<<"$n" || fail "(n) a rig file named by the map left the rig"
( cd "$cl/t" && git checkout -q ci/features.yaml )
echo "ok   merge-gates-selftest: (n) a rig file named by the map is still rig"
for x in "$p" "$q" "$d" "$e" "$h" "$(plan go.mod)"; do no_all "$x" || fail "(d) a step runs ./..."; done
echo "ok   merge-gates-selftest: (d) no step runs ./..."
# (o) a card's own check (features.py card-steps, ci/merge-gates.sh scripts): only the suite scripts the branch adds or changes
card() { python3 -I ci/features/features.py card-steps origin/next --files "$@"; }
only() { grep -v '^#' <<<"$1" | sed 's/|.*run\.sh / /'; }   # "<step> <suite> [--full] --no-go <scripts>", a line per step
o=$(card ci/features/projects/provision.sh pkg/store/x.go) || fail "(o) card-steps failed"
[ "$(only "$o")" = "card-projects-backend projects-backend --no-go ci/features/projects/provision.sh" ] || fail "(o) a changed script beside Go code gave: $(only "$o")"
o=$(card ci/features/runs/exit-table.sh) || fail "(o) card-steps failed on a nightly script"
[ "$(only "$o")" = "card-runs-backend-full runs-backend --full --no-go ci/features/runs/exit-table.sh" ] || fail "(o) a nightly script gave: $(only "$o")"
o=$(card ci/features/projects/deleted-by-the-card.sh ci/features/run.sh ci/features/ops/lib/update-rig.sh ci/box/M3.1.sh ci/box/real-leak.sh) || fail "(o) card-steps failed on a list with no script"
[ -z "$(only "$o")" ] && grep -q '^# ci/features/ops/lib/update-rig\.sh changed: .*pull request to main' <<<"$o" || fail "(o) a deleted script, run.sh, a lib file and ci/box gave: $o"
! python3 -I ci/features/features.py card-steps no-such-base >/dev/null 2>&1 || fail "(o) a base that is not there passed"
echo "ok   merge-gates-selftest: (o) a card's own check selects only its own added or changed scripts, with no Go tests"

#!/usr/bin/env bash
# A part that did not run is named as not run, never as OK or covered because a file of that name exists. The real ci/features/run.sh, ci/run-all, ci/lib.sh and the verdict of ops/slice-end.sh
# on stand-ins: an item that skips a part for the root half ci/box/M9.9.sh, which nothing here runs. (ci/merge-gates.sh: the same case in ci/gates/merge-gates-selftest.sh.)
set -euo pipefail; cd "$(dirname "$0")/../.."
unset $(git rev-parse --local-env-vars)
src=$PWD; T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
S=$T/tree; mkdir -p "$S/ci/features/zz" "$S/ci/box" "$S/data"
cp ci/run-all ci/lib.sh ci/rm.sh ci/liveguard.sh ci/owner.sh "$S/ci/"; cp ci/features/run.sh "$S/ci/features/run.sh"
stub() { mkdir -p "$(dirname "$S/$1")"; printf '#!/bin/bash\n%s\n' "$2" > "$S/$1"; chmod +x "$S/$1"; }
item() { stub "ci/features/${1%%-*}/${1#*-}.sh" "cd \"\$(dirname \"\$0\")/../../..\"; . ci/lib.sh; $2; finish"; }
printf 'print("script ci/features/zz/part.sh")\n' > "$S/ci/features/features.py"
stub ci/box/M9.9.sh 'exit 1'; stub ci/box/run.sh ':'
for f in ci/lock.sh ci/services.sh ci/cleanup.sh ci/stack; do stub $f ':'; done; stub ci/leak.sh '[ "$1" = compare ] || echo 0'; stub ci/checks.sh 'echo CHECKS OK'; echo rev > "$S/REVISION"
for n in $(sed -nE 's/^(alone|wall)=\(([^)]*)\).*/\2/p' ci/run-all); do item "$n" 'pass stand-in'; done
item zz-part 'skip_covered M9.9 "the live half"'
fail() { echo "FAIL notrun-named: $1"; shift; printf '%s\n' "$@" | sed 's/^/      /' | tail -n 15; exit 1; }

out=$(AO_CI_DATA=$S/data bash "$S/ci/features/run.sh" zz-backend 2>&1) || fail "a suite whose only fault is a part it could not run exits non-zero" "$out"
last=$(tail -n 1 <<<"$out")
grep -qx 'SUITE zz-backend NOT RUN in part (part: 1 part(s), NOT RUN: ci/box/M9.9.sh)' <<<"$last" && ! grep -qiE 'covered|SUITE [^ ]+ (OK|GREEN)' <<<"$(grep -E '^(PART|SUITE) ' <<<"$out")" \
  || fail "the suite does not say NOT RUN for the root half" "$out"
echo "ok   notrun-named: a suite with a part for a root half says NOT RUN and names the half, not OK and not covered"

out=$(AO_CI_SRC=$S AO_CI_DATA=$S/data timeout 120 "$S/ci/run-all" slice 2>&1) || fail "run-all is not ok with one part not run" "$out"
python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); sys.exit(not (d["ok"] is True and d["results"]["zz-part"] == "not-run" and "NOT RUN: ci/box/M9.9.sh" in d["skipped"]["zz-part"]))' "$S/data/last-run.json" \
  || fail "last-run.json does not hold the item as not-run with its half" "$(cat "$S/data/last-run.json")"
grep -qx 'NOT RUN in part (see skipped): zz-part ' <<<"$out" || fail "the end of the release run does not name the item" "$out"
echo "ok   notrun-named: the release run records not-run, never true, names the item at its end and stays ok"

sed -n "/<<'PY'/,/^PY\$/p" ops/slice-end.sh | sed '1d;$d' > "$T/verdict.py"; grep -q results "$T/verdict.py" || fail "ops/slice-end.sh has no verdict script"
python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); d["ok"]=False; d["results"]["zz-red"]=False; json.dump(d, open(sys.argv[2],"w"))' "$S/data/last-run.json" "$T/red.json"
rc=0; out=$(python3 -I "$T/verdict.py" "$T/red.json" rev 2>&1) || rc=$?
[ "$rc" = 1 ] && grep -q 'Red items: zz-red ' <<<"$out" || fail "slice-end counts a not-run item as red (exit $rc)" "$out"
echo "ok   notrun-named: the slice end does not count a not-run item as red"

#!/usr/bin/env bash
# M0.6 proof 0d: a CI verdict never says green for what it did not test (verification review 2026-11-11, A1 and A3). Each case is run on stand-ins; none touches the gate's tree or last-run.json.
#   1. ops/sync.sh is refused, in words, while a CI run holds the lock; the tree is untouched; once the lock is free it syncs. `--work` (ops/gt.sh, ops/fmt.sh) needs no lock and cannot reach the gate's tree.
#   2. ci/run-all: a run whose REVISION changes while it runs is not ok, and says why; it is stamped with the revision it started on.
#   3. ci/run-all: green is "ITEM RESULT: ALL PASS" in the item's log, not exit 0: an item that ends 0 without it is red; a SKIPPED item is red unless every skipped part names a root half that
#      `ci/box/run.sh all` runs (then its result is "not-run", last-run.json and the end of the output say so, and the run stays ok); a half that run.sh leaves to a person (M3.1) does not do that.
# The real ops/sync.sh, ci/run-all, ci/lock.sh, ci/lib.sh and ci/box/run.sh are used; the stand-in tree holds stub items. CI_LOCK_FILE gives the proof its own lock (the real one is held by the run running this).
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
unset CI_LOCKED; export XDG_RUNTIME_DIR=/run/user/$(id -u)
SRC=$PWD; T=$(mktemp -d /srv/ao_ci/data/p0d.XXXXXX); export CI_LOCK_FILE=$T/lock
trap 'rm -rf "$T"' EXIT
held() { ! flock -n "$CI_LOCK_FILE" true 2>/dev/null; }

echo "== 1. a sync is refused while a run holds the lock"
mkdir -p $T/repo/ops $T/dest $T/work; cp ops/sync.sh $T/repo/ops/; echo one > $T/repo/file
printf '#!/bin/sh\nshift\nexec sh -c "$*"\n' > $T/fakessh; chmod +x $T/fakessh   # the "box" is this machine: rsync's remote shell runs the command here
export SYNC_HOST=box SYNC_SSH=$T/fakessh SYNC_DEST=$T/dest/ SYNC_WORK_DEST=$T/work/
ci/lock.sh sleep 12 & sleep 1.5; held || fail "the stand-in run does not hold the lock"
out=$($T/repo/ops/sync.sh 2>&1); rc=$?; echo "   $out" | cut -c1-200
{ [ $rc != 0 ] && echo "$out" | grep -q 'REFUSED: a CI run holds'; } && pass "the sync is refused in words while the lock is held (rc $rc)" || fail "the sync was not refused (rc $rc): $out"
[ ! -e $T/dest/file ] && pass "the gate's tree was not written" || fail "the gate's tree was written under a held lock"
out=$($T/repo/ops/sync.sh --work 2>&1); [ $? = 0 ] && [ -e $T/work/file ] && [ ! -e $T/dest/file ] && pass "--work syncs to its own tree under a held lock and leaves the gate's tree alone" || fail "--work: $out"
for f in ops/gt.sh ops/fmt.sh; do grep -q 'ops/sync.sh --work' $f && ! grep -q 'ao_ci/src' $f && pass "$f works in the scratch tree only" || fail "$f still reaches the gate's tree /srv/ao_ci/src"; done
wait
out=$($T/repo/ops/sync.sh 2>&1); [ $? = 0 ] && [ -e $T/dest/file ] && pass "with the lock free the sync goes through" || fail "sync with a free lock: $out"
unset SYNC_HOST SYNC_SSH SYNC_DEST SYNC_WORK_DEST

mk() { # dir : a stand-in tree: the real run-all, lock.sh, lib.sh, box/run.sh, stub items
  S=$1; rm -rf $S; mkdir -p $S/ci/features $S/ci/box $S/data; cp ci/run-all ci/lock.sh ci/lib.sh ci/leak.sh $S/ci/; mkdir -p $S/bin; printf '#!/bin/sh\ncase "$*" in "volume ls -q") n=$(cat "$(dirname "$0")/../vols" 2>/dev/null || echo 0); while [ "$n" -gt 0 ]; do echo v$n; n=$((n-1)); done;; esac\n' > $S/bin/podman; chmod +x $S/bin/podman; cp ci/box/run.sh $S/ci/box/run.sh; echo rev-A > $S/REVISION
  printf '#!/bin/bash\necho CHECKS OK\n' > $S/ci/checks.sh; printf '#!/bin/bash\nexit 0\n' > $S/ci/services.sh; printf '#!/bin/bash\nexit 0\n' > $S/ci/stack
  for n in ops-rig-proofs cards-board engine-engine-gate engine-adversarial runs-harness-proofs ops-fence-proofs broker-walls broker-rails runs-exit-table cards-golden-path runs-harness-glue runs-agent-given cards-send-back tools-target-gateway zz-za; do item $n '. ci/lib.sh; pass fine; finish'; done
  chmod +x $S/ci/*.sh $S/ci/stack; }
item() { local f=$S/ci/features/${1%%-*}/${1#*-}.sh; mkdir -p "$(dirname "$f")"; printf '#!/bin/bash\ncd "$(dirname "$0")/../../.."\n%s\n' "$2" > "$f"; chmod +x "$f"; }   # <feature>-<script>, as ci/run-all names it
runall() { env PATH=$S/bin:$PATH AO_CI_SRC=$S AO_CI_DATA=$S/data timeout 300 $S/ci/run-all slice > $T/ra.out 2> $T/ra.err; echo $?; }
j() { python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(eval(sys.argv[2]))' $S/data/last-run.json "$1"; }

echo "== 2. a run whose source changes under it is not ok"
S=$T/t2; mk $S; rc=$(runall); [ "$(j 'd["ok"]')" = True ] && [ $rc = 0 ] && pass "control: a stand-in run with nothing wrong is ok" || { fail "control run not ok (rc $rc): $(tail -n 3 $T/ra.err)"; }
item zz-za 'echo rev-B > REVISION; . ci/lib.sh; pass fine; finish'   # what a sync during the run does
rc=$(runall)
[ "$(j 'd["ok"]')" = False ] && [ $rc != 0 ] && pass "the source changed mid-run: ok is false (rc $rc)" || fail "the source changed mid-run and the run is still ok (rc $rc)"
j 'd["changed"]' | sed 's/^/   /'; [ "$(j 'd["revision"]')" = rev-A ] && grep -q 'source changed under the run' < <(j 'd["changed"]') && pass "it says so in words and is stamped with the revision it started on" || fail "no words, or stamped with the wrong revision: $(j 'd["revision"]')"

echo "== 3. green is ITEM RESULT: ALL PASS"
S=$T/t3; mk $S; item zz-za 'echo "some output, exit 0, no result line"'
rc=$(runall); [ "$(j 'd["ok"]')" = False ] && [ "$(j 'd["results"]["zz-za"]')" = False ] && pass "an item that ends 0 without ITEM RESULT is red" || fail "an item without a result line counted green"
item zz-za '. ci/lib.sh; skip "a part"; finish'
rc=$(runall); [ "$(j 'd["ok"]')" = False ] && [ "$(j 'd["results"]["zz-za"]')" = False ] && grep -q 'not covered' < <(j 'd["skipped"]["zz-za"]') && pass "an item printing SKIPPED makes run-all not ok, and last-run.json says it is not covered" || fail "SKIPPED counted as green"
echo '#!/bin/bash' > $S/ci/box/M6.3.sh
item zz-za '. ci/lib.sh; skip_covered M6.3 "the live half"; finish'
rc=$(runall); [ "$(j 'd["ok"]')" = True ] && [ "$(j 'd["results"]["zz-za"]')" = not-run ] && grep -q 'ci/box/M6.3.sh' < <(j 'd["skipped"]["zz-za"]') && grep -q '^NOT RUN in part (see skipped): zz-za' $T/ra.err && pass "a skip for a root half that run.sh all runs is not-run, never true, stays ok and names the half: $(j 'd["skipped"]["zz-za"]' | cut -c1-90)" || fail "covered skip: $(j 'd["skipped"]')"
echo '#!/bin/bash' > $S/ci/box/M3.1.sh
item zz-za '. ci/lib.sh; skip_covered M3.1 "the real-model half"; finish'
rc=$(runall); [ "$(j 'd["ok"]')" = False ] && pass "a half that a person starts (run.sh skips it) does not cover" || fail "M3.1 counted as covering"
item zz-za '. ci/lib.sh; skip_covered M9.9 "no such half"; finish'
rc=$(runall); [ "$(j 'd["ok"]')" = False ] && pass "a half that does not exist does not cover" || fail "a missing half counted as covering"

echo "== 3b. a run that leaves a podman volume behind is not ok (the podman of the stand-in is a stub that lists the volumes in /vols)"
S=$T/t3b; mk $S; echo 4 > $S/vols; rc=$(runall); [ "$(j 'd["ok"]')" = True ] && grep -q '^none' < <(j 'd["leak"]') && pass "control: the volume count unchanged over the run: ok, and last-run.json says none" || fail "control: unchanged volumes not ok (rc $rc): $(j 'd["leak"]')"
item zz-za 'echo 7 > vols; . ci/lib.sh; pass fine; finish'
rc=$(runall); [ "$(j 'd["ok"]')" = False ] && [ $rc != 0 ] && grep -q 'LEAK: volumes grew from 4 to 7' < <(j 'd["leak"]') && pass "three volumes left behind: ok is false, last-run.json names the kind and the numbers" || fail "a leaked volume did not turn the run red (rc $rc): $(j 'd["leak"]')"

echo "== 4. a mutant is killed only when a named test fails (ci/engine/judge.py, the one judge of ci/engine/mutate.py and ci/broker/mutants.py)"
python3 ci/engine/judge_test.py > $T/judge.out 2>&1; jrc=$?; cat $T/judge.out
[ $jrc = 0 ] && pass "ci/engine/judge_test.py: a timeout or a build error is undecided, not a kill; an assertion failure is" || fail "ci/engine/judge_test.py (rc $jrc)"
finish

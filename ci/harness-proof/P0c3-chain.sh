#!/usr/bin/env bash
# M0.6 proof 0c3: a chain takes the CI lock ONCE (ci/chain.sh), so two chains never interleave their steps (parent of this proof: P0c2-lock-guards.sh). 13 Nov: hand-written chain scripts took ci/lock.sh per
# step, two chains ran at once, their steps alternated, and each step's `ci/stack up` rebuilt the shared stack under the other chain's next step; steps were "STOPPED from outside" and red-first checks never ran.
#   1. RED FIRST: two chains that lock per step (the old way, lock.sh per job) interleave: a step of B runs between two steps of A.
#   2. two chains through ci/chain.sh: the second one waits, names the first as the holder, and its first step starts only after the first chain's done file exists.
#   3. each chain writes one done line per step, and a `fail:` step that passes is NOT-RED while one that fails on its pattern is RED-OK, with the assertion line.
#      A `fail:` step whose test never printed its PASS or FAIL line is NOT-RUN (not NOT-RED).
#   4. a tree that is the gate's (/srv/ao_ci/src) is refused.
#   5. a chain outlives the session that started it (13 Nov: the close of the ssh session stopped chain-fn-r3d after 52 s, "STOPPED ... from outside"): chain.sh started from a shell returns at once, the chain runs as the
#      unit chain-NAME (ci/lock.sh --who names it) and completes after the caller's session is gone. The session is a scope (not a service, as a login is) that is stopped 3 s in, as a hang-up of the login does.
#   6. a stop still ends in a done file (`STOPPED at <step> by TERM`), and a container that ends does not end the chain (13 Nov: podman tells the unit's notify socket MAINPID=<conmon>, so the end of the first container
#      ended chain-fn-r3d after 21, 52 and 48 s; a real `podman run` here). RED FIRST: the same step in a bare Type=notify unit ends the unit.
#   7. a chain stops at the first red `pass` step: the steps after it are SKIPPED and run nothing; a red-first (`fail:`) step never stops it. RED FIRST: the proof's own check sees a step run after a red.
# The lock is a file of its own (CI_LOCK_FILE); the data goes to a directory of its own (CHAIN_DATA).
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh; . ops/pins.txt
unset CI_LOCKED CI_MAX CI_JOB; export XDG_RUNTIME_DIR=/run/user/$(id -u)
T=$(mktemp -d /srv/ao_ci/data/p0c3.XXXXXX); export CI_LOCK_FILE=$T/lock CHAIN_DATA=$T CHAIN_ENV=true
trap 'systemctl --user stop chain-pd.service chain-pe.service chain-pn.service p0c3-caller-$$.scope 2>/dev/null; rm -rf "$T"' EXIT
ts() { date +%s.%N; }

echo "== 1. red first: per-step locking interleaves two chains"
: > $T/order
oldway() { c=$1; for s in 1 2 3; do CI_LOCK_WAIT=60 ci/lock.sh bash -c "echo $c$s >> $T/order; sleep 2" ; sleep 0.3; done; }
oldway A & pa=$!; sleep 1; oldway B & pb=$!; wait $pa $pb
seq1=$(awk '{printf "%s ", $1}' $T/order); echo "   order: $seq1"
case "$seq1" in "A1 A2 A3 B1 B2 B3 ") fail "per-step locking did not interleave ($seq1): this proof cannot see the defect";; *) pass "per-step locking interleaves the chains ($seq1)";; esac

echo "== 2. one lock per chain"
: > $T/order
for c in A B; do printf '%s\n' "${c}1|60|pass|echo ${c}1 \$(date +%s.%N) >> $T/order; sleep 2" "${c}2|60|pass|echo ${c}2 \$(date +%s.%N) >> $T/order; sleep 2" "${c}3|60|pass|echo ${c}3 \$(date +%s.%N) >> $T/order; sleep 2" > $T/steps-$c; done
ci/chain.sh pa "$PWD" $T/steps-A > $T/A.out 2> $T/A.err & pa=$!
for i in $(seq 1 50); do [ -s $CI_LOCK_FILE.holder ] && break; sleep 0.2; done
ci/chain.sh pb "$PWD" $T/steps-B > $T/B.out 2> $T/B.err & pb=$!
wait $pa; ea=$?; endA=$(ts); ls $T/chain-pa/done >/dev/null 2>&1 && doneA=1 || doneA=0
wait $pb; eb=$?
seq2=$(awk '{printf "%s ", $1}' $T/order); echo "   order: $seq2"; sed 's/^/   B: /' $T/B.err | head -n 3
[ "$seq2" = "A1 A2 A3 B1 B2 B3 " ] && pass "the steps ran A1 A2 A3 then B1 B2 B3" || fail "the steps ran as: $seq2"
grep -q 'Holder: job=chain-pa ' $T/B.err && pass "the waiting chain named the holder: chain-pa" || fail "the waiter did not name chain-pa: $(cat $T/B.err)"
[ $ea = 0 ] && [ $eb = 0 ] && [ $doneA = 1 ] && pass "both chains ended 0; A's done file existed when A ended" || fail "exit codes $ea $eb, done file of A at its end: $doneA"
firstB=$(awk '$1=="B1"{print $2}' $T/order); awk -v a=$endA -v b=$firstB 'BEGIN{exit !(b+0 >= a-1)}' && pass "B1 started only after chain A ended" || fail "B1 started at $firstB, A ended at $endA"

echo "== 3. one done line per step; red-first steps"
[ "$(wc -l < $T/chain-pa/done)" = 3 ] && grep -q '^A2 rc=0 OK' $T/chain-pa/done && pass "chain-pa: one line per step" || { fail "chain-pa done:"; cat $T/chain-pa/done; }
printf '%s\n' "r1|30|fail:^FAIL  boom$|echo '      FAIL  boom assertion'; echo 'FAIL  boom'; exit 1" "r2|30|fail:^FAIL  boom$|echo 'PASS  boom'" "r3|30|fail:^FAIL  boom$|exit 3" "r4|30|fail:one~~two|echo '  FAIL  x'; echo one; echo two; exit 1" "r5|30|fail:^ *FAIL  zed$|echo '  PASS  other'; exit 1" > $T/steps-R
ci/chain.sh pr "$PWD" $T/steps-R > /dev/null 2>&1
cat $T/chain-pr/done | sed 's/^/   /'
grep -q 'r1:.FAIL  boom. rc=1 RED-OK | FAIL  boom  <= *FAIL  boom assertion' $T/chain-pr/done && pass "a step that fails on its pattern is RED-OK and shows the assertion before it" || fail "r1"
grep -qF 'r2:^FAIL  boom$ rc=0 NOT-RED' $T/chain-pr/done && pass "a red-first step that passes is NOT-RED" || fail "r2"
grep -qF 'r3:^FAIL  boom$ rc=3 NOT-RUN' $T/chain-pr/done && pass "a step that died before its test is NOT-RUN" || fail "r3"
grep -qF 'r5:^ *FAIL  zed$ rc=1 NOT-RUN' $T/chain-pr/done && pass "a red-first step whose test never printed its line is NOT-RUN, not NOT-RED" || fail "r5"
[ "$(grep -c '^r4:' $T/chain-pr/done)" = 2 ] && grep -q '^r4:two rc=1 RED-OK' $T/chain-pr/done && pass "two patterns, two lines" || fail "r4"

echo "== 4. the gate's tree is refused"
printf 'x|5|pass|true\n' > $T/steps-X
out=$(ci/chain.sh px /srv/ao_ci/src $T/steps-X 2>&1); rc=$?
[ $rc = 2 ] && echo "$out" | grep -q 'gate.s tree' && pass "refused (2) in words" || fail "rc $rc: $out"
echo "== 5. a chain outlives the session that started it"
printf '%s\n' "d1|60|pass|sleep 8" "d2|60|pass|echo second" > $T/steps-D
systemd-run --user --quiet --scope --unit=p0c3-caller-$$ -- ci/chain.sh pd "$PWD" $T/steps-D > $T/D.out 2>&1 & pc=$!
sleep 3; systemctl --user stop p0c3-caller-$$.scope 2>/dev/null; wait $pc; echo "   the caller ended; $(head -n 1 $T/D.out | cut -c1-150)"
who=$(ci/lock.sh --who); echo "   lock.sh --who after the session ended: $who"
case $who in *job=chain-pd\ *) pass "the chain holds the lock after its session ended (job=chain-pd)";; *) fail "no chain-pd holder after the session ended: $who";; esac
for i in $(seq 1 40); do [ -e $T/chain-pd/done ] && break; sleep 1; done
sed 's/^/   /' $T/chain-pd/done 2>/dev/null
grep -q '^d1 rc=0 OK' $T/chain-pd/done 2>/dev/null && grep -q '^d2 rc=0 OK' $T/chain-pd/done 2>/dev/null && pass "the chain completed and wrote its done file" || fail "no complete done file for chain-pd (output: $(tail -n 2 $T/chain-pd.out $T/D.out 2>/dev/null | tr '\n' ' '))"
# inside a service (this proof runs under ci/lock.sh) chain.sh would run inline; from a scope it starts its own unit, as from a login
unitchain() { systemd-run --user --quiet --scope --unit=p0c3-c-$1-$$ -- ci/chain.sh "$@" > /dev/null 2>&1; }
echo "== 6. a stop ends in a done file; a container does not end the chain"
printf '%s\n' "e1|60|pass|echo first" "e2|60|pass|sleep 60" "e3|60|pass|echo never" > $T/steps-E
unitchain pe "$PWD" $T/steps-E
for i in $(seq 1 30); do [ -e $T/chain-pe/e2.log ] 2>/dev/null && break; sleep 0.5; done
systemctl --user stop chain-pe.service 2>/dev/null
for i in $(seq 1 40); do [ -e $T/chain-pe/done ] && break; sleep 0.5; done
sed 's/^/   /' $T/chain-pe/done 2>/dev/null
grep -q '^STOPPED at e2 by TERM' $T/chain-pe/done 2>/dev/null && ! [ -e $T/chain-pe/e3.log ] && pass "a stopped chain has a done file naming the step and the signal" || fail "no STOPPED line for e2 in the done file"
step="podman run --rm --network none $PW_IMAGE_REF true; sleep 3; echo AFTER"   # a container of the pinned image; podman tells the unit's notify socket about it, and the unit ends with the container
systemd-run --user --quiet --collect --wait --unit=p0c3-bare-$$ -p Type=notify -p NotifyAccess=all -p StandardOutput=file:$T/bare.out bash -c "systemd-notify --ready; $step" > /dev/null 2>&1
grep -q AFTER $T/bare.out && fail "a bare notify unit survived a container: the red case is not red" || pass "red: a bare Type=notify unit ends with its first container (AFTER never printed)"
printf '%s\n' "n1|60|pass|$step" "n2|60|pass|echo second" > $T/steps-N
unitchain pn "$PWD" $T/steps-N
for i in $(seq 1 40); do [ -e $T/chain-pn/done ] && break; sleep 1; done
sed 's/^/   /' $T/chain-pn/done 2>/dev/null
grep -q '^n1 rc=0 OK | AFTER' $T/chain-pn/done 2>/dev/null && grep -q '^n2 rc=0 OK' $T/chain-pn/done 2>/dev/null && pass "the same step through chain.sh: the chain ran on to its last step" || fail "chain-pn did not complete"
echo "== 7. the first red pass-step stops the chain"
printf '%s\n' "s1|30|fail:^ *FAIL  zed\$|echo '  PASS  other'; exit 1" "s2|30|pass|echo fine" "s3|30|pass|echo boom; exit 1" "s4|30|pass|touch $T/s4-ran" "s5|30|fail:^ *FAIL  x\$|touch $T/s5-ran" > $T/steps-S
ci/chain.sh ps "$PWD" $T/steps-S > /dev/null 2>&1
sed 's/^/   /' $T/chain-ps/done
grep -q '^s3 rc=1 RED' $T/chain-ps/done && grep -qF 's4 SKIPPED after s3 red' $T/chain-ps/done && grep -qF 's5 SKIPPED after s3 red' $T/chain-ps/done && [ ! -e $T/s4-ran ] && [ ! -e $T/s5-ran ] && [ ! -e $T/chain-ps/s4.log ] && pass "a red pass-step stops the chain: later steps SKIPPED, not run" || fail "the steps after the red ran or are not marked SKIPPED"
grep -q '^s2 rc=0 OK' $T/chain-ps/done && grep -q '^s1:.* NOT-RUN' $T/chain-ps/done && pass "a red-first step that is not red (NOT-RUN) did not stop the chain: s2 ran" || fail "s1 stopped the chain"
finish

#!/usr/bin/env bash
# M0.6 proof 0c2: the CI lock says who holds it, and a job past its max is stopped (ci/lock.sh; the parent of this proof is P0c-ci-lock.sh). 12 Nov: a nightly run-all held ci.lock for 3 h 14 min in its soak
# and two sessions read process names as progress.
#   1. while a job runs, `ci/lock.sh --who` prints its holder record (job, commit, start, max, unit); with no job it says "free".
#   2. a waiter that is refused (CI_LOCK_WAIT) names the holder in its error and does not run its command.
#   3. a `sleep 300` with CI_MAX=20s is stopped at 20 s (not at 300 s, and not 20 s after it got the lock if it had to wait): the exit line says "STOPPED after 20s: sleep", the code is not 0,
#      nothing of its unit is left and the lock is free, and `--who` says free again.
# The lock is a file of its own (CI_LOCK_FILE): the real one belongs to the run that is running this.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
unset CI_LOCKED CI_MAX CI_JOB; export XDG_RUNTIME_DIR=/run/user/$(id -u)
T=$(mktemp -d /srv/ao_ci/data/p0c2.XXXXXX); export CI_LOCK_FILE=$T/lock; U=
cleanup() { [ -z "$U" ] || systemctl --user stop "$U" >/dev/null 2>&1; rm -rf "$T"; }
trap cleanup EXIT
who() { timeout 15 ci/lock.sh --who 2>&1; }   # bounded: a lock.sh without --who would wait for the lock like any command
held() { ! flock -n "$CI_LOCK_FILE" true 2>/dev/null; }

echo "== 1. --who"
[ "$(who)" = free ] && pass "no job: --who says free" || fail "no job: --who says '$(who)'"
t0=$(date +%s)
( CI_MAX=20s ci/lock.sh sleep 300 > $T/A.out 2> $T/A.err; echo $? > $T/A.rc ) &
for i in $(seq 1 50); do [ -s $CI_LOCK_FILE.holder ] && break; sleep 0.2; done
w=$(who); echo "   --who: $w"
U=$(echo "$w" | sed -n 's/.* unit=\([^ ]*\).*/\1/p')
case $w in "job=sleep commit="*" start="*"Z max=20s unit=ao-ci-run-"*".service") pass "--who names job, commit, start, max and unit while the job runs";; *) fail "--who while the job runs: '$w'";; esac
case $(echo "$w" | sed -n 's/.* commit=\([^ ]*\).*/\1/p') in ""|unknown) fail "the record has no commit (REVISION of the tree)";; *) pass "the record has a commit";; esac

echo "== 2. a refused waiter names the holder"
out=$(CI_LOCK_WAIT=2 ci/lock.sh echo ran 2>&1); rc=$?
echo "$out" | sed 's/^/   /'
{ [ $rc = 75 ] && echo "$out" | grep -q 'Holder: job=sleep ' && ! grep -qx ran < <(echo "$out"); } && pass "the waiter was refused (75), named the holder and did not run" || fail "the waiter: rc $rc: $out"

echo "== 3. the job is stopped at its max"
for i in $(seq 1 100); do [ -e $T/A.rc ] && break; sleep 0.5; done
el=$(( $(date +%s) - t0 )); rc=$(cat $T/A.rc 2>/dev/null); echo "   ended after $el s, exit $rc; stderr: $(cat $T/A.err)"
[ -e $T/A.rc ] && [ "$el" -lt 40 ] && pass "the job ended by itself after $el s" || fail "the job was still running after $el s"
grep -q 'STOPPED after 20s: sleep' $T/A.err && pass "the exit line says STOPPED after 20s: sleep" || fail "no 'STOPPED after 20s: sleep' line"
{ [ -n "$rc" ] && [ "$rc" != 0 ]; } && pass "the exit code is not 0 ($rc)" || fail "the exit code is '$rc'"
sleep 1
[ -n "$U" ] && ! systemctl --user is-active --quiet "$U" && pass "nothing of the job's unit is left" || fail "the unit $U is still there"
held && fail "the lock is still held after the stop" || pass "the lock is free after the stop"
[ "$(who)" = free ] && pass "--who says free again" || fail "--who after the stop: '$(who)'"
finish

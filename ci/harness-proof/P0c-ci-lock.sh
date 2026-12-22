#!/usr/bin/env bash
# M0.6 proof 0c: a CI run is a process tree it owns, and the CI lock is the run's for as long as any of that tree lives (ci/lock.sh, ops/units/ao-ci*.service).
# What went wrong: the nightly ao-ci.service hit its timeout; systemd TERMed only the main process (KillMode=process), which was the flock holding ci.lock; the lock was free while `run-all full`
# went on for 2.5 more hours, and other runs started over it. A slice unit stopped by hand left its broker and engine alive for 1.5 h.
#   1. a second run started while the first holds the lock says so, waits, and starts only after the first has ended;
#   2. stopping the run's unit (systemctl stop) or its timeout leaves no process of the run, the lock is never free while any of the run's work lives (a straggler that takes 4 s to die is
#      watched), and the shared stack (a container started the way ci/services.sh and ci/engine/pg.sh start theirs) keeps running.
#   5. a run started from a login (ssh) that loses its session: a hang-up stops the run whole and the lock stays till all of it is gone; a login killed outright leaves the run going and the lock held
#      to its end (the run is its own transient service; before, the lock went with the first TERM while the run's work lived on);
#   6. CI_LOCKED is honoured only from a process below the lock.sh that holds the lock: 1, a stale pid, an unrelated pid and a guess wait for the lock; a child of the holder goes straight through.
# The unit under test is the real ops/units/ao-ci.service with only ExecStart, WorkingDirectory, the timeout and the lock file swapped for a stand-in, so its KillMode is the one tested; the stand-in's
# main process is the lock re-exec line of the real ci/run-all, pointed at a stand-in run.
# CI_LOCK_FILE gives the proof its own lock: the real one is held by the run that is running this.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
unset CI_LOCKED; export XDG_RUNTIME_DIR=/run/user/$(id -u)
SRC=$PWD; T=$(mktemp -d /srv/ao_ci/data/p0c.XXXXXX); LOCKF=$T/lock; export CI_LOCK_FILE=$LOCKF
U=ci-lockprobe; UF=$HOME/.config/systemd/user/$U.service; MARK=lockprobe-straggler-$$; PG=lockprobe$$
cleanup() { systemctl --user stop $U.service >/dev/null 2>&1; rm -f "$UF"; systemctl --user daemon-reload >/dev/null 2>&1; pkill -f "$MARK" 2>/dev/null; ci/engine/pg.sh down $PG >/dev/null 2>&1; rm -rf "$T"; }
trap cleanup EXIT
held() { ! flock -n "$LOCKF" true 2>/dev/null; }   # true while somebody holds the lock

echo "== 1. a second run waits, in words, and starts after the first has ended"
cat > $T/hold.sh <<EOF
#!/bin/bash
echo "\$1 start \$(date +%s.%N)"; sleep \$2; echo "\$1 end \$(date +%s.%N)"
EOF
chmod +x $T/hold.sh
ci/lock.sh $T/hold.sh A 4 > $T/A 2> $T/A.err &
sleep 1
ci/lock.sh $T/hold.sh B 0 > $T/B 2> $T/B.err &
wait
sed 's/^/   /' $T/A $T/B $T/B.err
grep -q 'waiting for it' $T/B.err && pass "the second run says it waits for the first" || fail "the second run did not say it waits"
a_end=$(awk '$2=="end"{print $3}' $T/A); b_start=$(awk '$2=="start"{print $3}' $T/B)
[ -n "$a_end" ] && [ -n "$b_start" ] && awk -v a="$a_end" -v b="$b_start" 'BEGIN{exit !(b>=a)}' && pass "the second run started after the first had ended" || fail "second run started ($b_start) before the first ended ($a_end)"

echo "== 2. stopping the run's unit leaves nothing of the run, and the lock is held until then"
cat > $T/run.sh <<EOF
#!/bin/bash
# the stand-in run: a shared-stack container (started as the stack is), a straggler that takes 4 s to die when told to, and the run itself
[ "\$1" = stack ] && $SRC/ci/engine/pg.sh up $PG >/dev/null
bash -c 'exec -a $MARK bash -c "trap \"sleep 4; exit 0\" TERM; : > $T/up; while :; do sleep 0.2; done"' &
sleep 600
EOF
chmod +x $T/run.sh
unit() { # timeout-seconds, stack|nostack : install the real unit with a stand-in run
  mkdir -p "$(dirname "$UF")"
  # the stand-in main process is ci/run-all's own first lines (its re-exec under the lock), pointed at the stand-in run: what the unit starts is what the nightly starts
  { echo '#!/bin/bash'; echo "SRC=$SRC"; grep -m1 'ci/lock.sh \$SRC/ci/run-all' ci/run-all | sed -e 's|\$SRC/ci/run-all|'"$T"'/run.sh|'; } > $T/run-all; chmod +x $T/run-all
  sed -e "s|^ExecStart=.*|ExecStart=$T/run-all $2|" -e "s|^WorkingDirectory=.*|WorkingDirectory=$T|" -e "s|^TimeoutStartSec=.*|TimeoutStartSec=$1|" \
      -e "/^\[Service\]/a Environment=CI_LOCK_FILE=$LOCKF" ops/units/ao-ci.service > "$UF"
  systemctl --user daemon-reload; }
gone() { ! pgrep -f "$MARK" >/dev/null; }   # no straggler
watch_lock() { # while the straggler lives, the lock must be held: count the samples where it is not
  local bad=0 n=0; while ! gone && [ $n -lt 150 ]; do n=$((n+1)); held || { bad=$((bad+1)); [ $bad = 1 ] && diag >&2; }; sleep 0.1; done; echo "$bad of $n samples"; }
diag() { # what to look at when the lock is free while the run lives (one red inside a slice run, never reproduced alone): who holds the lock file, what the unit and its cgroup hold, the unit's log
  echo "   --- diag: /proc/locks for $(stat -c %i $LOCKF): $(grep ":$(stat -c %i $LOCKF) " /proc/locks | tr '\n' ';')"; echo "   --- diag: the unit:"; systemctl --user status $U.service --no-pager -n 15 2>&1 | sed 's/^/   | /'
  echo "   --- diag: processes of the run:"; ps -eo pid,ppid,stat,cgroup:60,args --width 200 | grep -E "$MARK|lock\.sh|run\.sh|run-all" | grep -v grep | sed 's/^/   | /'; echo "   --- diag: environment seen by the unit's lock.sh: CI_LOCK_FILE=$(tr '\0' '\n' < /proc/$(systemctl --user show $U.service -p MainPID --value)/environ 2>/dev/null | grep -E '^CI_LOCK' | tr '\n' ' ')"; }
up_wait() { for i in $(seq 1 60); do [ -e $T/up ] && { [ "$1" = nostack ] || podman exec aoeg-pg-$PG true 2>/dev/null; } && return 0; sleep 1; done; return 1; }

unit 20min stack
systemctl --user start --no-block $U.service
up_wait stack && pass "the stand-in run is up: its straggler and the stack container live" || fail "the stand-in run did not come up"
held && pass "the lock is held while the run lives" || fail "the lock is free while the run lives"
stack_pid=$(podman inspect -f '{{.State.Pid}}' aoeg-pg-$PG 2>/dev/null)
t0=$(date +%s.%N)
( systemctl --user stop $U.service; echo "   systemctl stop returned after $(echo "$(date +%s.%N) - $t0" | bc | cut -c1-5) s" ) &
stop_pid=$!
sleep 0.5
r=$(watch_lock); echo "   lock not held while the straggler lived: $r"
case $r in "0 of "*) pass "the lock was held the whole time the run's work lived";; *) fail "the lock was free while the run's work lived ($r)";; esac
wait $stop_pid
gone && pass "no process of the run is left after systemctl stop" || fail "a process of the run is left after systemctl stop: $(pgrep -af "$MARK" | head -n 2)"
held && fail "the lock is still held after the unit stopped" || pass "the lock is free once the unit is gone"
[ "$(podman inspect -f '{{.State.Running}}' aoeg-pg-$PG 2>/dev/null)" = true ] && podman exec aoeg-pg-$PG true 2>/dev/null \
  && pass "the shared-stack container keeps running after the unit is stopped" || fail "the stack container died with the unit"
cg=$(ps -o cgroup= -p "$(podman inspect -f '{{.State.ConmonPid}}' aoeg-pg-$PG 2>/dev/null)" 2>/dev/null)
case $cg in *"$U.service"*) fail "the stack's conmon sits in the unit's cgroup ($cg)";; "") fail "conmon of the stack container not found";; *) pass "the stack's conmon is outside the unit's cgroup ($(echo "$cg" | sed 's|.*/||'))";; esac

echo "== 3. the same at the unit's timeout"
pkill -f "$MARK" 2>/dev/null; sleep 1; rm -f $T/up
unit 8 nostack
systemctl --user start --no-block $U.service
up_wait nostack || fail "the stand-in run did not come up"
for i in $(seq 1 40); do [ "$(systemctl --user is-active $U.service)" = failed ] && break; sleep 1; done
echo "   unit: $(systemctl --user show $U.service -p Result,ActiveState | tr '\n' ' ')"
[ "$(systemctl --user show $U.service -p Result --value)" = timeout ] && pass "the unit ended by its timeout" || fail "the unit did not end by its timeout"
gone && pass "no process of the run is left after the timeout" || fail "a process of the run is left after the timeout: $(pgrep -af "$MARK" | head -n 2)"
held && fail "the lock is still held after the timeout" || pass "the lock is free after the timeout"

echo "== 5. a run started from a login that loses its session"
cat > $T/login.sh <<EOF
#!/bin/bash
# the stand-in run of a login: a straggler that takes 4 s to die when told to (as in 2.), then it works for a long time (\$1=long) or 6 s (\$1=short)
bash -c 'exec -a $MARK bash -c "trap \"sleep 4; exit 0\" TERM; : > $T/up5-\$0; while :; do sleep 0.2; done"' \$1 &
[ "\$1" = long ] && sleep 600 || sleep 6
pkill -f $MARK
EOF
chmod +x $T/login.sh
session() { # ci/lock.sh <login.sh $1> the way an ssh login runs it: in a scope of its own, not in a service; the pid of that lock.sh goes to $T/wpid-$1
  systemd-run --user --scope --quiet bash -c "cd $SRC; ci/lock.sh $T/login.sh $1 >$T/login-$1.out 2>&1 & echo \$! > $T/wpid-$1; wait" >/dev/null 2>&1 &
  for i in $(seq 1 100); do [ -e $T/up5-$1 ] && [ -s $T/wpid-$1 ] && break; sleep 0.2; done; [ -e $T/up5-$1 ]; }
session long && pass "the login's run is up (its straggler lives)" || fail "the login's run did not come up"
held && pass "the lock is held while the run lives" || fail "the lock is free while the run lives"
unitn=$(systemctl --user list-units --all --plain --no-legend 'ao-ci-run-*' | awk '{print $1}' | head -n 1)
[ -n "$unitn" ] && pass "the run is its own service ($unitn), not a process of the login" || fail "no ao-ci-run-* service: the run lives in the login's cgroup"
kill -HUP "$(cat $T/wpid-long)"   # what sshd does to a session that is gone
r=$(watch_lock); echo "   lock not held while the straggler lived: $r"
case $r in "0 of "*) pass "after the hang-up the lock was held the whole time the run's work lived";; *) fail "after the hang-up the lock was free while the run's work lived ($r)";; esac
sleep 1; gone && pass "the hang-up stopped the run whole" || fail "a process of the run is left after the hang-up"
held && fail "the lock is still held after the run is gone" || pass "the lock is free once the run is gone"
session short && pass "the second login's run is up" || fail "the second login's run did not come up"
kill -KILL "$(cat $T/wpid-short)"   # the login killed outright: nothing could pass anything on
sleep 1; held && pass "the run goes on and holds the lock after its login was killed" || fail "the lock is free after the login was killed, the run's work lives"
for i in $(seq 1 100); do held || break; sleep 0.2; done; for i in $(seq 1 50); do gone && break; sleep 0.2; done; gone && pass "the run ended by itself, nothing of it is left" || fail "a process of the run is left"
held && fail "the lock is still held after the run ended" || pass "the lock is free after the run ended"

echo "== 6. CI_LOCKED is honoured only from below the process that holds the lock"
ci/lock.sh $T/hold.sh H 8 > $T/H 2>&1 & sleep 1.5
held || fail "the holder is not holding"
hp=$(pgrep -f "lock.sh $T/hold.sh H" | tail -n 1)
for claim in 1 99999999 "$hp" ""; do
  out=$(CI_LOCKED=$claim CI_LOCK_WAIT=1 ci/lock.sh echo ran 2>&1); rc=$?
  { [ $rc = 75 ] && ! grep -qx ran < <(echo "$out"); } && pass "CI_LOCKED='$claim' from an unrelated process waits and is refused (rc 75), the command did not run" || fail "CI_LOCKED='$claim' from an unrelated process: rc $rc: $out"
done
wait
cat > $T/inner.sh <<EOF
#!/bin/bash
$SRC/ci/lock.sh echo inside-ran
EOF
chmod +x $T/inner.sh
out=$(CI_LOCK_WAIT=1 ci/lock.sh $T/inner.sh 2>&1); echo "$out" | grep -qx inside-ran && pass "a child of the holder goes straight through (no second lock, no waiting)" || fail "a child of the holder did not run: $out"

cat > $T/runlike.sh <<EOF
#!/bin/bash
# a runner the way ci/run.sh and ci/run-all are: ask whether the caller already holds the lock, else take it and run itself below it
$SRC/ci/lock.sh --held || exec $SRC/ci/lock.sh $T/runlike.sh "\$@"
echo runlike-ran
EOF
chmod +x $T/runlike.sh
out=$(timeout 30 $T/runlike.sh 2>&1); [ "$(echo "$out" | grep -c '^runlike-ran$')" = 1 ] && pass "a runner that asks --held first runs once, below the lock (no loop of lock.sh and runner)" || fail "the runner looped or did not run: $(echo "$out" | head -n 3)"
for f in ci/run.sh ci/run-all; do grep -q 'ci/lock.sh --held ||' $f && pass "$f asks --held before it takes the lock" || fail "$f does not ask --held"; done

echo "== 4. every runner takes the lock through ci/lock.sh"
bad=$(grep -nE 'flock.*ci\.lock' ci/run-all ci/run.sh ci/box/run.sh ci/engine/flake.sh ci/engine/chaos.sh ci/features/*/*.sh 2>/dev/null | awk '{l=$0; sub(/^[^:]*:[0-9]*:/,"",l); sub(/#.*/,"",l); if (l ~ /flock.*ci\.lock/) print}' | head)
[ -z "$bad" ] && pass "no runner holds ci.lock with a flock of its own" || fail "a runner holds ci.lock with its own flock: $bad"
finish

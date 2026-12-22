#!/usr/bin/env bash
# M0.6 proof 0g: a stack part whose process is gone is never reported up, and the owner brings it back. Slice-end 2026-11-12: the wall proxy (aoci-wall-squid) was dead (conmon and squid gone) while
# `podman inspect` said Running=true; `ci/stack up` and `need` read that record and left it, every real run of M3.2 got "the proxy does not let this run reach the provider host", and nothing said why.
# The owner now judges by the processes (State.Pid and State.ConmonPid of `podman inspect` must exist), and one start path keeps a container's supervisor out of a unit that ends.
#   1. both processes of a part killed behind podman's back (`kill -9` of State.Pid and ConmonPid): `ci/stack check` is red in words, `ci/stack need` fails naming the part and creates nothing, `ci/stack up` recreates it.
#   2. only the supervisor killed (the container's process lives on, orphaned): the same; `up` also takes the orphan away, nothing is left running.
#   3. the cause: a container started by a unit that ends (what TestWallSquidKilledFailsClosed did to the shared proxy) loses its supervisor with the unit and is dead behind podman's back (`check` is red);
#      started by the owner (`ci/stack need`) it is alive after the same unit ended.
#   5. a stopped part whose bind-mount source is gone (it was made from a finished merge job's tree; a reboot stopped it) cannot start again: `ci/stack up` recreates it
#      instead of starting it and waiting on nothing (2026-12-18: aoci-mcp after the reboot held a gate 17 min).
#   4. the owner never takes a part away under an item that is attached to it; an entry whose pid the kernel gave to another process (start time differs) attaches nothing (M0.5 takes the stack down; it runs alone, and a registry entry of a live item makes `down` refuse in words).
# Everything here happens on an instance of its own, `probe-p0g` (ci/services.sh: the same owner functions as the real parts): the shared stack is in use by other lanes of a run-all meanwhile.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
export XDG_RUNTIME_DIR=/run/user/$(id -u)
P=probe-p0g; C=aoci-probe-p0g; A=/srv/ao_ci/stack-attach
pids() { podman inspect -f '{{.State.Pid}} {{.State.ConmonPid}}' $C 2>/dev/null; }
cid() { podman inspect -f '{{.ID}}' $C 2>/dev/null; }
X=""; trap '[ -z "$X" ] || kill $X 2>/dev/null; rm -f $A/$P.*; ci/stack down $P >/dev/null 2>&1' EXIT
echo "== 1. both processes killed behind podman's back"
ci/stack up $P >/dev/null 2>&1 || fail "the probe did not come up"
id0=$(cid); set -- $(pids); kill -9 "$1" "$2"; sleep 1
echo "   podman says: $(podman inspect -f '{{.State.Status}}' $C 2>&1 | head -n 1) (State.Pid $1, ConmonPid $2 are gone)"
out=$(ci/stack check $P 2>&1); rc=$?
{ [ $rc != 0 ] && echo "$out" | grep -q "FAIL $P" && echo "$out" | grep -q 'no longer exists'; } && pass "ci/stack check: red, and it says which process is gone ($(echo "$out" | head -n 1 | cut -c1-150))" || fail "check did not go red in words (rc $rc): $out"
out=$(ci/stack need $P 2>&1); rc=$?
{ [ $rc != 0 ] && echo "$out" | grep -q "$P" && echo "$out" | grep -q 'no longer exists' && [ "$(cid)" = "$id0" ]; } && pass "ci/stack need: fails in words naming the part, creates nothing" || fail "need did not refuse in words, or changed the container (rc $rc): $out"
ci/stack up $P >/dev/null 2>&1; rc=$?
{ [ $rc = 0 ] && ci/stack check $P >/dev/null 2>&1 && [ "$(cid)" != "$id0" ]; } && pass "ci/stack up: recreated it, and check is green (a new container, both processes alive)" || fail "up did not bring it back (rc $rc): $(ci/stack check $P 2>&1)"
echo "== 2. only the supervisor killed: the container's process lives on without it"
set -- $(pids); main=$1; kill -9 "$2"; sleep 1
kill -0 "$main" 2>/dev/null && echo "   the container's own process $main still runs (orphaned)"
out=$(ci/stack check $P 2>&1); rc=$?
{ [ $rc != 0 ] && echo "$out" | grep -q 'no longer exists'; } && pass "ci/stack check: red" || fail "check stayed green with the supervisor gone (rc $rc): $out"
ci/stack up $P >/dev/null 2>&1; rc=$?
{ [ $rc = 0 ] && ci/stack check $P >/dev/null 2>&1 && ! kill -0 "$main" 2>/dev/null; } && pass "ci/stack up: recreated it, the orphan is gone, check is green" || fail "up left the orphan or the part red (rc $rc, orphan alive: $(kill -0 "$main" 2>/dev/null && echo yes || echo no))"
echo "== 3. the cause: a container started by a unit that ends"
unit() { systemd-run --user --quiet --wait --collect -p WorkingDirectory=$PWD -E XDG_RUNTIME_DIR=$XDG_RUNTIME_DIR "$@"; }
podman kill $C >/dev/null 2>&1; unit bash -c "podman start $C >/dev/null"; sleep 1
out=$(ci/stack check $P 2>&1); rc=$?
{ [ $rc != 0 ] && echo "$out" | grep -q 'no longer exists'; } && pass "started by a unit that has ended (podman start): its supervisor ended with the unit, and check is red though podman says '$(podman inspect -f '{{.State.Status}}' $C)'" || fail "a container started from a unit that ended is still up, so the placement is not the cause (rc $rc): $out"
ci/stack up $P >/dev/null 2>&1; podman kill $C >/dev/null 2>&1; unit bash -c "ci/stack need $P >/dev/null"; sleep 1
ci/stack check $P >/dev/null 2>&1 && pass "started by the owner (ci/stack need) from a unit that has ended: alive, check is green" || fail "the owner's start did not survive the unit: $(ci/stack check $P 2>&1)"
echo "== 5. a stopped part whose mounted tree is gone is recreated, not started"
S5=$(mktemp -d); mkdir -p $S5/a/ci $S5/b/ci; cp -r ci/fake $S5/a/ci/fake; cp -r ci/fake $S5/b/ci/fake
ci/stack down $P >/dev/null 2>&1; STACK_SRC=$S5/a ci/stack up $P >/dev/null 2>&1; id5=$(cid); podman stop -t 1 $C >/dev/null 2>&1; rm -r $S5/a
out=$(STACK_SRC=$S5/b ci/stack up $P 2>&1); rc=$?
{ [ $rc = 0 ] && [ -n "$id5" ] && [ "$(cid)" != "$id5" ] && STACK_SRC=$S5/b ci/stack check $P >/dev/null 2>&1; } && pass "ci/stack up: the part that cannot start (its mount source is gone) is recreated and runs" || fail "up did not recreate the unstartable part (rc $rc, id $id5 -> $(cid)): $out"
ci/stack down $P >/dev/null 2>&1; rm -r $S5; ci/stack up $P >/dev/null 2>&1   # case 4 needs the part up, from this tree
echo "== 4. the owner takes nothing away under an attached item"
sleep 300 & X=$!; mkdir -p $A
echo 1 > $A/$P.$X   # the same pid with another start time: a reused pid (a run killed by a reboot left its entry), not an item
out=$(ci/stack down $P 2>&1); rc=$?
{ [ $rc = 0 ] && ! podman container exists $C && [ ! -e $A/$P.$X ]; } && pass "an entry whose pid now names another process (start time differs) does not hold the part: down works and forgets it" || fail "a reused pid held the part (rc $rc): $out"
ci/stack up $P >/dev/null 2>&1
awk '{print $22}' /proc/$X/stat > $A/$P.$X   # the live item: its pid and its start time
out=$(ci/stack down $P 2>&1); rc=$?
{ [ $rc != 0 ] && echo "$out" | grep -q 'REFUSED' && podman container exists $C; } && pass "ci/stack down with an item attached: refused in words, the part is still there" || fail "down took a part away under an attached item (rc $rc): $out"
kill $X 2>/dev/null; wait $X 2>/dev/null; rm -f $A/$P.$X; X=""
ci/stack down $P >/dev/null 2>&1; ! podman container exists $C && pass "the item ended: down works" || fail "down did nothing after the item ended"
finish

#!/usr/bin/env bash
# The soak clears its own tag's leftover engines and refuses to start over a live soak of the tag (ci/engine/leftovers.sh). Stand-ins carry the real command lines
# (exec -a), under a scratch root, so nothing real is touched; a bystander engine of ANOTHER tag must survive.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
R=$(mktemp -d /srv/ao_ci/data/leftovers.XXXXXX); export SOAK_ROOT=$R/soak CHAOS_OUT=$R/out; mkdir -p $SOAK_ROOT $CHAOS_OUT
fake() { { sleep 307.31 | ( exec -a "$1" cat >/dev/null ); } >/dev/null 2>&1 & }   # a process whose command line is exactly $1 (cat waits on the sleep's pipe)
cnt() { pgrep -u "$(id -u)" -f -c "^$1\$"; }
E1="$SOAK_ROOT/t1/src/bin/engd chaos"; E2="$SOAK_ROOT/t2/src/bin/engd chaos"; S2="bin/chaos -dir $CHAOS_OUT/t2 -rundir x"
fake "$E1"; fake "$E1"; fake "$E2"; sleep 1
[ "$(cnt "$E1")" = 2 ] && [ "$(cnt "$E2")" = 1 ] || fail "the stand-ins did not start"
ci/engine/leftovers.sh t1 > $R/o1 2>&1; rc=$?
[ $rc = 0 ] && pass "no live soak of t1: it goes on" || fail "refused without a live soak (exit $rc)"
[ "$(cnt "$E1")" = 0 ] && pass "both leftover engines of t1 are killed ($(cat $R/o1))" || fail "a leftover engine of t1 survived"
[ "$(cnt "$E2")" = 1 ] && pass "the engine of another tag (t2) is not touched" || fail "the engine of t2 was killed"
fake "$S2"; sleep 1
ci/engine/leftovers.sh t2 > $R/o2 2>&1; rc=$?
[ $rc = 3 ] && [ "$(cnt "$E2")" = 1 ] && pass "a live soak of t2 is refused (exit 3) and its engine left alone: $(cat $R/o2)" || fail "live soak of t2: exit $rc, engines of t2=$(cnt "$E2")"
pkill -u "$(id -u)" -f "^sleep 307.31\$"; rm -rf $R
finish

#!/usr/bin/env bash
# T-RERUN (slice 2 finding 2): work must not be lost. A retry after a kill, and a Re-run after a stop at a cap, are new runs of the same agent on the same card; by the design (4.5,
# R15, agreement 13) they continue its SESSION and its WORK: the same directory for /state and /work, and the verb `deliver`. Real flow: the walled launcher, the real broker, the fake
# harness writing a file into /work and recording every verb it was woken with in /state/verbs.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh; . ci/prod/walls-stack.sh; . ci/prod/lib.sh
wsof() { echo "$RD/ws-$(q "select uid from ao.cards where id=$1")-engineer"; }
runs_ge() { [ "$(q "select count(*) from ao.runs where card_id=$1")" -ge "$2" ]; }
verbs() { tr '\n' ' ' < $(wsof $1)/state/verbs 2>/dev/null; }
newtest trerun 18313; engd; until_t 20 api_up
echo "== T-RERUN: a retry and a Re-run continue the session and keep the work"
# 1. killed from outside while running: the engine retries (a new run); the retry is a deliver on the same directory
id=$(newcard "k1 s=25 write=/work/keep.txt" adv-rw); api "move?card=$id&to=build" >/dev/null; until_t 60 is_state $id running; sleep 3
ws=$(wsof $id); s1=$(cat $ws/state/session 2>/dev/null); n=$(cname $id); podman kill $n >/dev/null 2>&1
until_t 60 runs_ge $id 2; until_t 60 is_state $id waiting_gate
[ "$(verbs $id)" = "start deliver " ] && pass "1. killed, retried: the wakes were '$(verbs $id)'" || fail "1. wakes: '$(verbs $id)' (want 'start deliver ')"
[ -n "$s1" ] && [ "$(cat $ws/state/session)" = "$s1" ] && pass "1. the session id is the same after the retry ($s1)" || fail "1. session '$s1' became '$(cat $ws/state/session 2>/dev/null)'"
[ "$(wc -l < $ws/work/keep.txt 2>/dev/null)" = 2 ] && pass "1. the file in /work is still there and the retry added to it" || fail "1. /work/keep.txt: $(cat $ws/work/keep.txt 2>&1 | head -3)"
[ "$(ls -d $RD/ws-* 2>/dev/null | wc -l)" = 1 ] && [ "$(q "select count(distinct container_name) from ao.runs where card_id=$id")" = 2 ] && pass "1. two runs, one directory for the agent on this card" || fail "1. directories: $(ls -d $RD/ws-* | wc -l), runs: $(q "select count(*) from ao.runs where card_id=$id")"
# 2. stopped at a cap (exit 15): Blocked, "Re-run continues it"; the Re-run is a deliver on the same directory
id=$(newcard "k2 s=1 x=15 write=/work/keep.txt" adv-rw); api "move?card=$id&to=build" >/dev/null; until_t 60 is_state $id blocked
ws=$(wsof $id); s1=$(cat $ws/state/session 2>/dev/null); api "rerun?card=$id" >/dev/null; until_t 60 runs_ge $id 2; until_t 60 is_state $id blocked; sleep 2
[ "$(verbs $id)" = "start deliver " ] && pass "2. stopped at a cap, Re-run: the wakes were '$(verbs $id)'" || fail "2. wakes: '$(verbs $id)'"
[ -n "$s1" ] && [ "$(cat $ws/state/session)" = "$s1" ] && [ "$(wc -l < $ws/work/keep.txt)" = 2 ] && pass "2. same session ($s1), and the first run's file in /work is still there with the Re-run's line after it" || fail "2. session '$s1' -> '$(cat $ws/state/session 2>/dev/null)', work: $(cat $ws/work/keep.txt 2>&1 | head -3)"
# 3. the card's first run has no session to continue (it died before the harness wrote one): the Re-run is a start, not a deliver that the harness answers with exit 10
id=$(newcard "k3 s=1 x=15" adv-rw); api "move?card=$id&to=build" >/dev/null; until_t 60 is_state $id blocked; ws=$(wsof $id); rm -f $ws/state/session; api "rerun?card=$id" >/dev/null
until_t 60 runs_ge $id 2; until_t 60 is_state $id blocked; sleep 2
[ "$(verbs $id)" = "start start " ] && [ "$(q "select count(*) from ao.runs where card_id=$id and exit_code=10")" = 0 ] && pass "3. with no session on disk the Re-run is a start ('$(verbs $id)'), not exit 10" || fail "3. wakes '$(verbs $id)', exit 10 runs: $(q "select count(*) from ao.runs where card_id=$id and exit_code=10")"
cleanup_test
finish

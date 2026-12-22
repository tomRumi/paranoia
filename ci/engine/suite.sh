#!/usr/bin/env bash
# The adversarial engine suite (design 4.10, A1-A10; S5b's tests ported). A permanent CI gate: ci/features/engine/adversarial.sh runs it, ci/run-all runs it nightly.
# usage: ci/engine/suite.sh [test ...]   (no argument: all). Runs under ao_ci with real podman, the real engine (ci/engine/engd) and the fake harness.
# Timings: the graph unit is a second here (TIMEOUT_UNIT=1s), a no-progress limit of N is N seconds.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/engine/lib.sh
api_up() { grep -q loop_age < <(api health); }
settle() { ci/stack need pg >/dev/null 2>&1; }

t1a() { echo "== T1a: kill -9 the engine mid-container: the container keeps running, the card reaches the gate, one start"
  newtest t1a 18101; engd; until_t 20 api_up
  id=$(newcard "t1a s=14"); api "move?card=$id&to=build" >/dev/null
  until_t 20 is_state $id running; n=$(cname $id); killmine 9; sleep 2
  alive "$n" && pass "container $n still running with the engine dead" || fail "container gone with the engine"
  engd; until_t 20 api_up
  until_t 40 is_state $id waiting_gate && pass "the card reached the gate after the restart" || fail "state is $(st $id)"
  [ "$(starts_of $n)" = 1 ] && pass "the container was started exactly once" || fail "starts: $(starts_of $n)"
  cleanup_test; }

t1b() { echo "== T1b: the container is killed from outside (and the engine with it): retried once as an infrastructure failure, then Blocked INFRA"
  newtest t1b 18102; engd; until_t 20 api_up
  id=$(newcard "t1b s=40"); api "move?card=$id&to=build" >/dev/null
  until_t 20 is_state $id running; n=$(cname $id); killmine 9; podman kill $n >/dev/null 2>&1; engd; until_t 20 api_up
  until_t 30 runs_is $id 2 && pass "a second run (attempt 2) started after the first was killed" || fail "no second run"
  n2=$(q "select container_name from ao.runs where card_id=$id order by id desc limit 1"); until_t 15 alive "$n2"; podman kill $n2 >/dev/null 2>&1
  until_t 30 is_state $id blocked; d=$(detail $id)
  [ "$(st $id)" = blocked ] && echo "$d" | grep -q 'retries are used up' && [ "$(q "select blocked_tag from ao.cards where id=$id")" = INFRA ] && pass "killed again: Blocked INFRA, \"$d\"" || fail "state $(st $id): $d"
  [ "$(starts_of $n)" = 1 ] && [ "$(starts_of $n2)" = 1 ] && pass "each of the two containers was started once" || fail "starts $(starts_of $n) $(starts_of $n2)"
  cleanup_test; }

t1c() { echo "== T1c: engine killed and the container removed behind its back: Blocked \"vanished\", Re-run recovers"
  newtest t1c 18103; engd; until_t 20 api_up
  id=$(newcard "t1c s=8"); api "move?card=$id&to=build" >/dev/null
  until_t 20 is_state $id running; n=$(cname $id); killmine 9; podman rm -f -v -t0 $n >/dev/null; engd; until_t 20 api_up
  until_t 30 is_state $id blocked; d=$(detail $id)
  echo "$d" | grep -q vanished && pass "Blocked: $d" || fail "state $(st $id): $d"
  api "rerun?card=$id" | sed 's/^/      rerun: /'
  until_t 40 is_state $id waiting_gate && pass "Re-run started a new attempt and reached the gate" || fail "after re-run: $(st $id)"
  cleanup_test; }

t1d() { echo "== T1d: the engine dies right after podman run, before the commit: the next tick re-attaches, one container"
  newtest t1d 18104; F='[{"point":"after_start","match":"t1d","do":"exit","once":true}]'
  engd FAULTS="$F"; until_t 20 api_up
  id=$(newcard "t1d s=8"); api "move?card=$id&to=build" >/dev/null
  until_t 20 bash -c "! kill -0 $EPID 2>/dev/null"; kill -0 $EPID 2>/dev/null && fail "engine did not die at the fault" || pass "engine died inside the window (after podman run, before commit)"
  n=$(q "select name from (select 1) x, lateral (select 'x' as name) y limit 0"); n=$(head -n 1 $RD/starts.log)
  alive "$n" && pass "container $n is running although the row says starting: $(st $id)" || fail "no container"
  engd FAULTS="$F"; until_t 20 api_up
  until_t 40 is_state $id waiting_gate && pass "card continued to the gate" || fail "state $(st $id)"
  [ "$(wc -l < $RD/starts.log)" = 1 ] && pass "one container start in total" || fail "starts: $(cat $RD/starts.log | tr '\n' ' ')"
  [ "$(q "select count(*) from ao.history where card_id=$id and action='run.reattach'")" -ge 1 ] && pass "history says re-attached" || fail "no re-attach row"
  cleanup_test; }

t2() { echo "== T2: clean restart (SIGTERM), Postgres down at start, kill -9 with five runs, Postgres restart in flight"
  newtest t2 18105; engd; until_t 20 api_up
  id=$(newcard "t2a s=10"); api "move?card=$id&to=build" >/dev/null; until_t 20 is_state $id running; n=$(cname $id)
  killmine 15; sleep 1.5; alive "$n" && pass "SIGTERM: the engine stopped, the container kept running" || fail "container gone after SIGTERM"
  engd; until_t 40 is_state $id waiting_gate && [ "$(starts_of $n)" = 1 ] && pass "2a: after the clean restart the card finished its run, one start" || fail "2a: $(st $id)"
  killmine 9; podman stop -t 1 "$(pg_container)" >/dev/null 2>&1; sleep 1; engd; sleep 4
  api_up && fail "2b: the driver answered with Postgres down (it should wait)" || pass "2b: engine started while Postgres is down: it waits, it does not crash ($(kill -0 $EPID 2>/dev/null && echo alive))"
  pg_up 2>&1; until_t 40 api_up && pass "2b: Postgres back, the engine is up" || fail "2b: engine never came up"
  id2=$(newcard "t2b s=2"); api "move?card=$id2&to=build" >/dev/null; until_t 40 is_state $id2 waiting_gate && pass "2b: and works" || fail "2b: card $(st $id2)"
  ids=""; for i in 1 2 3 4 5; do c=$(newcard "t2c$i s=14"); ids="$ids $c"; api "move?card=$c&to=build" >/dev/null; done
  for c in $ids; do until_t 20 is_state $c running; done; killmine 9; sleep 1; engd; until_t 20 api_up
  ok=1; for c in $ids; do until_t 60 is_state $c waiting_gate || ok=0; done
  [ $ok = 1 ] && pass "2c: kill -9 with five runs: all five reached the gate" || fail "2c: not all at the gate"
  bad=0; for c in $ids; do [ "$(starts_of $(cname $c))" = 1 ] || bad=1; done; [ $bad = 0 ] && pass "2c: every container started exactly once" || fail "2c: a container started more than once"
  ids=""; for i in 1 2 3; do c=$(newcard "t2d$i s=10"); ids="$ids $c"; api "move?card=$c&to=build" >/dev/null; done
  for c in $ids; do until_t 20 is_state $c running; done; podman restart -t 1 "$(pg_container)" >/dev/null 2>&1; sleep 2; until_t 30 api_up
  ok=1; for c in $ids; do until_t 60 is_state $c waiting_gate || ok=0; done; [ $ok = 1 ] && pass "2d: Postgres restarted with three runs in flight: all reached the gate" || fail "2d: not all at the gate"
  [ "$(q "select count(*) from ao.cards where state='blocked'")" = 0 ] && pass "2d: no card was falsely blocked" || fail "2d: a card is blocked: $(q "select state_detail from ao.cards where state='blocked' limit 1")"
  cleanup_test; }

tgate() { echo "== TGATE: an owner gate has no timer, over restarts; approve twice; wrong gate 409"
  newtest tgate 18109; engd; until_t 20 api_up
  id=$(newcard "tgate s=1"); api "move?card=$id&to=build" >/dev/null; until_t 30 is_state $id waiting_gate
  [ "$(q "select due_at is null from ao.cards where id=$id")" = t ] && pass "an owner gate has no due_at: it waits as long as the owner takes" || fail "due_at is set at an owner gate"
  killmine 9; engd; until_t 20 api_up; killmine 15; sleep 1; engd; until_t 20 api_up
  [ "$(q "select due_at is null from ao.cards where id=$id")" = t ] && [ "$(st $id)" = waiting_gate ] && pass "still waiting, still no due_at, after kill -9 and SIGTERM" || fail "the gate moved: $(st $id)"
  c=$(apic "approve?card=$id&node=n9"); [ "$c" = 409 ] && pass "approve at the wrong gate: 409" || fail "wrong gate gave $c"
  r1=$(api "approve?card=$id&node=n4&cmd=once"); r2=$(api "approve?card=$id&node=n4&cmd=once")
  echo "$r2" | grep -q 'duplicate' && pass "same approve twice: second is \"$r2\"" || fail "second approve said: $r2 (first: $r1)"
  [ "$(q "select count(*) from ao.commands where id='once'")" = 1 ] && [ "$(q "select count(*) from ao.decisions where card_id=$id and chosen='approve'")" = 1 ] && pass "one command row, one decision" || fail "rows"
  until_t 30 is_state $id done && pass "card finished" || fail "state $(st $id)"
  cleanup_test; }

t10() { echo "== T10 / A7: duplicate events: six parallel starts with one command id, two engines racing"
  newtest t10 18110; engd; engd_on 18111; until_t 20 api_up
  id=$(newcard "t10 s=8")
  pids=""; for i in 1 2 3 4 5 6; do (api "move?card=$id&to=build&cmd=same-start" > $RD/par$i.txt) & pids="$pids $!"; done; wait $pids   # not a bare wait: the engines are our children too
  applied=$(cat $RD/par*.txt | grep -c 'placed in'); dup=$(cat $RD/par*.txt | grep -c 'duplicate')
  [ "$applied" = 1 ] && [ "$dup" = 5 ] && pass "six parallel starts: 1 applied, 5 \"duplicate command ignored\"" || fail "applied $applied duplicates $dup: $(cat $RD/par*.txt | sort | uniq -c | tr '\n' ' ')"
  [ "$(q "select count(*) from ao.commands where id='same-start'")" = 1 ] && pass "one command row" || fail "command rows"
  until_t 40 is_state $id waiting_gate; [ "$(wc -l < $RD/starts.log)" = 1 ] && pass "one container for the card, with two engines ticking" || fail "container starts: $(cat $RD/starts.log | tr '\n' ' ')"
  ids=""; for i in 1 2 3 4 5 6 7 8; do c=$(newcard "t10b$i s=3"); ids="$ids $c"; api "move?card=$c&to=build" >/dev/null; done
  ok=1; for c in $ids; do until_t 60 is_state $c waiting_gate || ok=0; done; [ $ok = 1 ] && pass "eight cards, two engines: all at the gate" || fail "not all at the gate"
  [ "$(sort $RD/starts.log | uniq -d | wc -l)" = 0 ] && [ "$(wc -l < $RD/starts.log)" = 9 ] && pass "nine containers, none started twice" || fail "starts: $(sort $RD/starts.log | uniq -c | sort -rn | head -n 3 | tr '\n' ' ')"
  pids=""; for c in $ids; do api "approve?card=$c&node=n4&cmd=ap$c" >/dev/null & pids="$pids $!"; curl -s -m 15 "http://127.0.0.1:18111/approve?card=$c&node=n4&cmd=ap$c" >/dev/null & pids="$pids $!"; done; wait $pids
  [ "$(q "select count(*) from ao.decisions where kind='gate' and chosen='approve'")" = 8 ] && pass "the same approve sent to both engines: eight decisions, no more" || fail "decisions $(q "select count(*) from ao.decisions where kind='gate' and chosen='approve'")"
  cleanup_test; }

a1() { echo "== A1: a transition panics after a dirty write, next to a healthy card"
  newtest a1 18121; engd FAULTS='[{"point":"begin","match":"poison-panic","do":"panic_dirty"}]'; until_t 20 api_up
  p=$(newcard "poison-panic"); g=$(newcard "healthy s=1"); api "move?card=$p&to=build" >/dev/null; api "move?card=$g&to=build" >/dev/null
  until_t 40 is_state $p blocked; d=$(detail $p)
  echo "$d" | grep -q 'gave up after 3 attempts at n2' && pass "poison card Blocked: $d" || fail "poison card: $(st $p) $d"
  [ "$(q "select count(*) from ao.effects where kind='dirty'")" = 0 ] && pass "0 dirty rows left by the panicking transitions (rolled back)" || fail "dirty rows: $(q "select count(*) from ao.effects where kind='dirty'")"
  until_t 30 is_state $g waiting_gate && pass "the healthy card finished its work and waits at the gate" || fail "healthy card: $(st $g)"
  kill -0 $EPID 2>/dev/null && pass "the engine process kept running" || fail "engine died"
  cleanup_test; }

a2() { echo "== A2: a card that kills the process (os.Exit); a supervisor restarts it: 3 deaths, then Blocked"
  newtest a2 18122; rm -f $RD/stop $RD/deaths
  ( while [ ! -f $RD/stop ]; do env AO_DSN="$DSN" PORT=$PORT RUNDIR=$RD INSTANCE=$INST TX_TIMEOUT=2s FAULTS='[{"point":"begin","match":"poison-exit","do":"exit"}]' $BIN serve >>$RD/engd.log 2>&1 </dev/null; echo x >> $RD/deaths; sleep 0.5; done ) &
  sup=$!; until_t 20 api_up; p=$(newcard "poison-exit"); g=$(newcard "healthy s=1"); api "move?card=$p&to=build" >/dev/null; api "move?card=$g&to=build" >/dev/null
  until_t 40 is_state $p blocked; touch $RD/stop; d=$(detail $p); deaths=$(wc -l < $RD/deaths)
  echo "$d" | grep -q 'the engine died or hung during the transition' && pass "Blocked: $d" || fail "state $(st $p): $d"
  [ "$deaths" = 3 ] && pass "exactly 3 engine deaths, then the cap" || fail "engine deaths: $deaths (a crash loop that never ends is what the claim counter prevents)"
  killmine 9; wait $sup 2>/dev/null; cleanup_test; }

a3() { echo "== A3: a card whose transition hangs; a healthy card behind it: finishes in under 15 s with 4 workers, and faster than with one"
  declare -A T
  for W in 1 4; do
    newtest a3 18123; engd WORKERS=$W TX_TIMEOUT=8s FAULTS='[{"point":"begin","match":"poison-hang","do":"hang"}]'; until_t 20 api_up
    p=$(newcard "poison-hang"); api "move?card=$p&to=build" >/dev/null; sleep 1
    g=$(newcard "healthy s=2"); t0=$(date +%s.%N); api "move?card=$g&to=build" >/dev/null
    until_t 60 is_state $g waiting_gate; T[$W]=$(echo "$(date +%s.%N) - $t0" | bc | cut -c1-5); echo "      WORKERS=$W: the healthy card reached the gate after ${T[$W]} s"
    if [ $W = 4 ]; then until_t 60 is_state $p blocked; echo "$(detail $p)" | grep -q 'gave up after 3 attempts' && pass "the hanging card is Blocked after 3 attempts: $(detail $p)" || fail "hanging card: $(st $p)"; fi
    cleanup_test
  done
  awk "BEGIN{exit !(${T[4]} < 15)}" && pass "with 4 workers the healthy card was done in ${T[4]} s (< 15 s)" || fail "4 workers: ${T[4]} s"
  awk "BEGIN{exit !(${T[4]} < ${T[1]})}" && pass "faster than with one worker (${T[4]} s < ${T[1]} s): no head-of-line blocking" || fail "no difference: ${T[4]} vs ${T[1]}"; }

a4() { echo "== A4: the connection dies inside a transition after podman run: rollback, attempt refunded, next tick re-attaches, one container"
  newtest a4 18124; engd FAULTS='[{"point":"after_start","match":"a4","do":"kill_backend","once":true}]'; until_t 20 api_up
  id=$(newcard "a4 s=6"); api "move?card=$id&to=build" >/dev/null
  until_t 40 is_state $id waiting_gate && pass "the card reached the gate" || fail "state $(st $id): $(detail $id)"
  [ "$(wc -l < $RD/starts.log)" = 1 ] && pass "one container start" || fail "starts: $(wc -l < $RD/starts.log)"
  [ "$(q "select count(*) from ao.history where card_id=$id and action='run.reattach'")" -ge 1 ] && pass "history says re-attached" || fail "no re-attach"
  [ "$(q "select attempts from ao.cards where id=$id")" = 0 ] && pass "attempt counter back at 0 (refunded, then reset)" || fail "attempts $(q "select attempts from ao.cards where id=$id")"
  cleanup_test; }

a5() { echo "== A5: every engine backend killed three times in a second, five cards running, six rounds: 30 of 30 done, one start each, no false Block"
  newtest a5 18125; engd WORKERS=4 FAULTS="${A5_FAULTS:-}"; until_t 20 api_up; ids=""
  for r in 1 2 3 4 5 6; do
    cur=""; for i in 1 2 3 4 5; do c=$(newcard "a5r${r}c$i s=3" adv-auto); cur="$cur $c"; api "move?card=$c&to=build" >/dev/null; done; ids="$ids $cur"
    for k in 1 2 3; do sleep 1; q "select count(pg_terminate_backend(pid)) from pg_stat_activity where datname='$DB' and pid<>pg_backend_pid()" >/dev/null; done
    for c in $cur; do until_t 60 settled $c; done   # done, or blocked: a false Block must fail fast, not after 60 s a card
  done
  n=$(q "select count(*) from ao.cards where state='done'"); b=$(q "select count(*) from ao.cards where state='blocked'")
  [ "$n" = 30 ] && [ "$b" = 0 ] && pass "30 of 30 done, 0 Blocked" || fail "done $n, blocked $b: $(q "select state_detail from ao.cards where state='blocked' limit 2")"
  [ "$(wc -l < $RD/starts.log)" = 30 ] && [ "$(sort $RD/starts.log | uniq -d | wc -l)" = 0 ] && pass "30 containers, none started twice" || fail "starts $(wc -l < $RD/starts.log), repeated $(sort $RD/starts.log | uniq -d | wc -l)"
  cleanup_test; }

a6() { echo "== A6: a bad image and a bad next node; healthy cards unaffected"
  newtest a6 18126; engd; until_t 20 api_up
  bi=$(newcard "badimg"); bn=$(newcard "badnext s=1" adv-badnext); g=$(newcard "healthy s=1")
  for c in $bi $g; do api "move?card=$c&to=build" >/dev/null; done; api "move?card=$bn&to=build" >/dev/null
  until_t 60 is_state $bi blocked; d=$(detail $bi); echo "$d" | grep -q 'gave up after 3 attempts at n3; last: prepare: image' && pass "bad image Blocked with the reason: $d" || fail "bad image: $(st $bi) $d"
  until_t 60 is_state $bn blocked; d=$(detail $bn); echo "$d" | grep -q 'gave up after 3 attempts at n3; last: graph has no node' && pass "bad next node Blocked with the reason: $d" || fail "bad next: $(st $bn) $d"
  [ "$(st $g)" = waiting_gate ] && pass "the healthy card is at its gate, unaffected" || fail "healthy: $(st $g)"
  cleanup_test; }

a9() { echo "== A9: the pinned graph loses the card's node: Blocked with the reason, never silent"
  newtest a9 18129; engd; until_t 20 api_up
  id=$(newcard "a9 s=1"); api "move?card=$id&to=build" >/dev/null; until_t 30 is_state $id waiting_gate
  psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "update ao.workflow_versions set graph=graph" >/dev/null 2>&1 && pass "an UPDATE that keeps the graph is allowed" || fail "benign update refused"
  out=$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "update ao.workflow_versions set graph = jsonb_set(graph,'{nodes}',(select jsonb_agg(n) from jsonb_array_elements(graph->'nodes') n where n->>'id' <> 'n4'))" 2>&1)
  echo "$out" | grep -q 'immutable' && pass "a workflow version cannot be changed in place: $(echo "$out" | head -n 1 | cut -c1-90)" || fail "a version was edited in place: $out"
  killmine 9; psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "set session_replication_role=replica; update ao.workflow_versions set graph = jsonb_set(graph,'{nodes}',(select jsonb_agg(n) from jsonb_array_elements(graph->'nodes') n where n->>'id' <> 'n4'))" >/dev/null 2>&1
  q "update ao.cards set due_at=now() where id=$id" >/dev/null; engd; until_t 20 api_up; until_t 40 is_state $id blocked; d=$(detail $id)
  echo "$d" | grep -q 'graph has no node' && pass "Blocked with the reason: $d" || fail "state $(st $id): $d"
  cleanup_test; }

a11() { echo "== A11 (G5): the connection dies at the start of four attempts in a row: each is given back, the card is never Blocked and still finishes"
  newtest a11 18131; engd FAULTS='[{"point":"begin","match":"a11","do":"kill_backend","times":4}]'; until_t 20 api_up
  id=$(newcard "a11 s=1"); api "move?card=$id&to=build" >/dev/null
  until_t 90 is_state $id waiting_gate && pass "the card reached the gate after four broken connections" || fail "state $(st $id): $(detail $id)"
  [ "$(q "select count(*) from ao.cards where state='blocked'")" = 0 ] && pass "never Blocked (a broken connection is not the card's fault)" || fail "blocked: $(detail $id)"
  [ "$(ls -a $RD | grep -c '^\.fault-.*-[0-9]$')" = 4 ] && pass "the fault fired four times" || fail "faults fired: $(ls -a $RD | grep -c '^\.fault-')"
  cleanup_test; }

a12() { echo "== A12 (G3 janitor): the engine dies right after the commit that ended a run, before it removed the container: the janitor removes it"
  newtest a12 18132; engd JANITOR_EVERY=2s FAULTS='[{"point":"after_commit","match":"a12","node":"n4","do":"exit","once":true}]'; until_t 20 api_up
  id=$(newcard "a12 s=3"); api "move?card=$id&to=build" >/dev/null; n=; until_t 20 has_run $id; n=$(cname $id)
  until_t 40 bash -c "! kill -0 $EPID 2>/dev/null"; kill -0 $EPID 2>/dev/null && fail "the engine did not die at the fault" || pass "the engine died after the commit, before the removal"
  exists_c $n && pass "the container $n of the finished run is still there" || fail "the container is gone already: the window was not hit"
  engd JANITOR_EVERY=2s; until_t 20 api_up
  until_t 30 bash -c "! podman container exists $n" && pass "the janitor removed it" || fail "container $n left behind"
  until_t 40 is_state $id waiting_gate && pass "and the card went on to its gate" || fail "state $(st $id)"
  cleanup_test; }

a13() { echo "== A13 (G3 inspect): podman inspect fails for three seconds with something other than \"no such container\": the card waits, it is not declared vanished"
  newtest a13 18133; cat > $RD/podman <<SH
#!/bin/sh
if [ "\$1" = inspect ] && [ -f $RD/inspect-fail ]; then echo "Error: cannot connect to the podman socket" >&2; exit 125; fi
exec $(command -v podman) "\$@"
SH
  chmod +x $RD/podman; engd PODMAN=$RD/podman; until_t 20 api_up
  id=$(newcard "a13 s=10"); api "move?card=$id&to=build" >/dev/null; until_t 30 is_state $id running
  touch $RD/inspect-fail; sleep 3; rm -f $RD/inspect-fail
  until_t 40 is_state $id waiting_gate && pass "the card reached its gate after the failing inspects" || fail "state $(st $id): $(detail $id)"
  [ "$(q "select count(*) from ao.history where card_id=$id and summary like '%vanished%'")" = 0 ] && pass "never called vanished" || fail "declared vanished: $(detail $id)"
  cleanup_test; }

# A15 and A16 make the two cards MEET inside the counted window (fault "rendezvous": each waits until the other has arrived, at most 8 s). With the lock the second card
# cannot arrive, the first waits out the 8 s and goes on; without it both arrive at once and count the same free place. A fixed sleep was not enough: one NOTIFY wakes one worker
# and the others wake on the safety poll, and on a box with a busy disk the second claim could come after the first had committed (review F6: A10 wiplock went green once,
# and again in a nightly run under load with a 2.5 s sleep).
a15() { echo "== A15 (slot lock): two cards count the free slots at the same moment with one slot free: only one agent starts"
  newtest a15 18135; q "update ao.settings set value='1' where key='max_agents_global'" >/dev/null
  engd WORKERS=4 FAULTS='[{"point":"slots_counted","match":"a15","do":"rendezvous","ms":8000}]'; until_t 20 api_up
  a=$(newcard "a15a s=4"); b=$(newcard "a15b s=4"); (api "move?card=$a&to=build" >/dev/null) & p1=$!; (api "move?card=$b&to=build" >/dev/null) & p2=$!; wait $p1 $p2
  max=0; for i in $(seq 1 40); do c=$(q "select count(*) from ao.runs where status in ('starting','running') and slot_pool is not null"); [ $c -gt $max ] && max=$c; sleep 0.15; done
  [ $max -le 1 ] && pass "never more than one live run with one slot (max seen $max)" || fail "$max live runs with one slot: the count raced"
  cleanup_test; }

a16() { echo "== A16 (WIP lock): two cards enter a one-card WIP stage at the same moment: only one holds the place"
  newtest a16 18136; q "update ao.projects set wip_limit=1 where slug='adv-wip'" >/dev/null
  engd WORKERS=4 FAULTS='[{"point":"wip_counted","match":"a16","do":"rendezvous","ms":8000}]'; until_t 20 api_up
  a=$(newcard "a16a s=6" adv-wip); b=$(newcard "a16b s=6" adv-wip); (api "move?card=$a&to=build" >/dev/null) & p1=$!; (api "move?card=$b&to=build" >/dev/null) & p2=$!; wait $p1 $p2
  max=0; for i in $(seq 1 40); do c=$(q "select count(*) from ao.cards where wip_held"); [ $c -gt $max ] && max=$c; sleep 0.15; done
  [ $max -le 1 ] && pass "never more than one card holding the place (max seen $max)" || fail "$max cards hold a one-card WIP stage: the count raced"
  cleanup_test; }

a17() { echo "== A17 (F3): a podman that hangs on ONE card (with a child that holds the pipe) holds no other card and no worker past its bound"
  newtest a17 18137; cat > $RD/podman <<SH
#!/bin/sh
# every call that names the poisoned card hangs, through a child that keeps the output pipe open (the way conmon and shells do)
if [ -s $RD/poison ] && echo "\$*" | grep -q "\$(cat $RD/poison)"; then sleep 611 & wait; fi
exec $(command -v podman) "\$@"
SH
  chmod +x $RD/podman; engd PODMAN=$RD/podman WORKERS=2 TX_TIMEOUT=4s; until_t 20 api_up
  p=$(newcard "a17-poison s=2"); q "select uid from ao.cards where id=$p" > $RD/poison
  api "move?card=$p&to=build" >/dev/null; sleep 1; ids=""
  for i in 1 2 3 4; do c=$(newcard "a17-ok$i s=2"); ids="$ids $c"; api "move?card=$c&to=build" >/dev/null; done
  t0=$SECONDS; ok=1; for c in $ids; do until_t 30 is_state $c waiting_gate || ok=0; done
  [ $ok = 1 ] && pass "four healthy cards reached their gate in $((SECONDS-t0)) s while the poisoned one hangs (2 workers, 4 s bound)" || fail "healthy cards held up: $(for c in $ids; do st $c; done | tr '\n' ' ')"
  age=$(api health | sed -n 's/.*"loop_age_s[a-z]*":\([0-9.]*\).*/\1/p'); echo "      loop age while a call hangs: ${age:-?} s"
  awk "BEGIN{exit !(${age:-99} < 12)}" && pass "the loop kept turning (age ${age} s)" || fail "loop age ${age} s"
  # design 4.5 / G3 (review of the second fix round, finding 1): a podman that does not answer is NOT a reason to block or to burn attempts. The card waits, says why, and comes back by itself.
  sleep 16; d=$(detail $p); att=$(q "select count(*) from ao.history where card_id=$p and action='engine.attempt_failed'")
  [ "$(st $p)" != blocked ] && echo "$d" | grep -q 'Podman does not answer' && [ "$att" = 0 ] && pass "the poisoned card waits with its reason on show and burned no attempt: $d" || fail "poisoned card: $(st $p) attempts-failed=$att $d"
  : > $RD/poison  # podman answers again: the card comes back by itself, and no hung child is left
  until_t 40 is_state $p waiting_gate && pass "podman answers again: the poisoned card came back by itself and reached its gate" || fail "the poisoned card did not come back: $(st $p) $(detail $p)"
  sleep 12; left=$(pgrep -f "sleep 611" | grep -v $$ | wc -l); [ "$left" = 0 ] && pass "no hung podman child is left running" || { fail "$left hung children left"; pkill -f 'sleep 611'; }
  cleanup_test; }

a18() { echo "== A18 (F1, F5): podman run is slow before it creates the container, and its client comes back late (a stalled box): one start, no false Block, no live container removed"
  newtest a18 18138; R=$(command -v podman); cat > $RD/podman <<SH
#!/bin/sh
if [ "\$1" = run ] && [ -f $RD/before ]; then sleep 8; fi
$R "\$@"; rc=\$?
if [ "\$1" = run ] && [ -f $RD/after ]; then sleep 8; fi
exit \$rc
SH
  chmod +x $RD/podman; engd PODMAN=$RD/podman WORKERS=4; until_t 20 api_up
  touch $RD/before; b=$(newcard "a18-before s=3"); api "move?card=$b&to=build" >/dev/null
  until_t 60 is_state $b waiting_gate && pass "start 8 s late: the card reached its gate" || fail "slow start: $(st $b): $(detail $b)"
  [ "$(starts_of $(cname $b))" = 1 ] && pass "started once" || fail "starts: $(starts_of $(cname $b))"
  rm -f $RD/before; touch $RD/after; a=$(newcard "a18-after s=14"); api "move?card=$a&to=build" >/dev/null
  until_t 60 is_state $a waiting_gate && pass "client back 8 s late: the card reached its gate" || fail "late client: $(st $a): $(detail $a)"
  [ "$(starts_of $(cname $a))" = 1 ] && pass "started once" || fail "starts: $(starts_of $(cname $a))"
  [ "$(q "select count(*) from ao.cards where state='blocked'")" = 0 ] && [ "$(q "select count(*) from ao.history where summary like '%vanished%'")" = 0 ] && pass "nothing Blocked, nothing vanished, no failed attempt" || fail "blocked/vanished: $(q "select left(state_detail,100) from ao.cards where state='blocked'")"
  cleanup_test; }

a19() { echo "== A19 (F10): podman stop from outside (exit 143, no cancel): retried as an infrastructure failure, then Blocked INFRA in words, never \"not in the exit table\""
  newtest a19 18139; engd; until_t 20 api_up
  id=$(newcard "a19 s=30"); api "move?card=$id&to=build" >/dev/null
  until_t 20 is_state $id running; n=$(cname $id); podman stop -t 3 $n >/dev/null 2>&1
  until_t 30 runs_is $id 2 && pass "stopped from outside: a second run (attempt 2) started" || fail "no second run: $(st $id): $(detail $id)"
  r1=$(q "select status||' '||coalesce(fail_tag,'')||' '||reason||' exit '||coalesce(exit_code::text,'') from ao.runs where card_id=$id order by id limit 1")
  echo "$r1" | grep -q '^failed INFRA stopped from outside' && echo "$r1" | grep -q 'exit 143$' && pass "run 1 ended as an infrastructure failure, exit 143: $r1" || fail "run 1: $r1"
  n2=$(q "select container_name from ao.runs where card_id=$id order by id desc limit 1"); until_t 20 alive "$n2"; podman stop -t 3 $n2 >/dev/null 2>&1
  until_t 30 is_state $id blocked; d=$(detail $id)
  echo "$d" | grep -q 'stopped from outside' && ! grep -q 'exit table' < <(echo "$d") && [ "$(q "select blocked_tag from ao.cards where id=$id")" = INFRA ] && pass "stopped again: Blocked INFRA in words: $d" || fail "state $(st $id): $d"
  cleanup_test; }

ALL="t1a t1b t1c t1d t2 tgate t10 a1 a2 a3 a4 a5 a6 a9 a11 a12 a13 a15 a16 a17 a18 a19"
if [ "${BASH_SOURCE[0]}" = "$0" ]; then   # run as a script: the tests. Sourced (ci/prod/*.sh runs the same scenarios on the walled launcher and the broker): only the functions.
  for t in ${@:-$ALL}; do $t; done
  finish
fi

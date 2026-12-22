#!/usr/bin/env bash
# Production test 1 on the walled launcher and the broker: 1a worker killed mid-run (the broker stays up, the socket is still served, one container), 1b worker and container
# killed, 1c crash between save and rm / container removed behind the engine's back, 1d crash after podman run before commit. The scenarios are ci/engine/suite.sh's own.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh; . ci/prod/walls-stack.sh; . ci/prod/lib.sh
t1a_broker() { echo "== T1a (walls): the broker is a process of its own: killing the engine leaves it and the run's socket up"
  newtest t1a 18301; engd; until_t 20 api_up
  id=$(newcard "t1a s=14"); api "move?card=$id&to=build" >/dev/null
  until_t 30 is_state $id running; n=$(cname $id); b0=$(cat $RD/broker.pid); sd=$(sock_of $id)
  killmine 9; sleep 2
  alive "$n" && pass "container $n keeps running with the engine dead" || fail "container gone"
  kill -0 $b0 2>/dev/null && [ -S "$sd/broker.sock" ] && pass "the broker (pid $b0) is up and still serves the run's socket $(basename $sd)" || fail "broker or socket gone with the engine"
  engd; until_t 20 api_up; until_t 60 is_state $id waiting_gate && pass "after the restart the card reaches the gate" || fail "state $(st $id): $(detail $id)"
  [ "$(starts_of $n)" = 1 ] && pass "one start of the container" || fail "starts $(starts_of $n)"
  [ "$(q "select count(*) from ao.tool_calls tc join ao.runs r on r.id=tc.run_id where r.card_id=$id and tc.tool='submit_result' and tc.status='ok'")" = 1 ] && pass "the run's one factory call is on record once (the model/tool call was not repeated)" || fail "tool_calls: $(q "select string_agg(tc.tool||':'||tc.status,',') from ao.tool_calls tc join ao.runs r on r.id=tc.run_id where r.card_id=$id")"
  # design 1a says "history re-attach": the engine writes that row only when a LAUNCH finds the container (1d below). A run it already marked running is simply polled on, so no row is expected here.
  cleanup_test; }
t1a_broker; t1b; t1c; t1d
finish

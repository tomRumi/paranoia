#!/usr/bin/env bash
# T-EXIT (backlog M2.3): every row of the exit table (design 4.5) through the real launcher (own network, design 6.2 flags, real conmon timeout, real cgroup OOM) and the real
# broker, with the fake contract harness doing the exiting. Each row names the card state, the blame tag and the words the card shows. A row the engine does not implement says so
# in a NOT RUN line (never a green): the parked row (exit 0 with an open ask_owner question, design 5.5).
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh; . ci/prod/walls-stack.sh; . ci/prod/lib.sh
# row <name> <card title> <graph> <state> <tag> <words in state_detail> <run status> <run fail_tag>
row() { local name=$1 title=$2 graph=$3 state=$4 tag=$5 words=$6 rst=$7 rtag=$8
  id=$(newcard "$title" "$graph"); api "move?card=$id&to=build" >/dev/null
  until_t ${ROWWAIT:-60} is_state $id $state; local d bt rs rt; d=$(detail $id); bt=$(q "select coalesce(blocked_tag,'') from ao.cards where id=$id"); rs=$(q "select status from ao.runs where card_id=$id order by id desc limit 1"); rt=$(q "select coalesce(fail_tag,'') from ao.runs where card_id=$id order by id desc limit 1")
  if [ "$(st $id)" = "$state" ] && [ "$bt" = "$tag" ] && echo "$d" | grep -qE "$words" && [ "$rs" = "$rst" ] && [ "$rt" = "$rtag" ]; then pass "$name -> $state/$tag, run $rs/$rt: $d"; else fail "$name: state $(st $id) tag '$bt' run $rs/$rt detail: $d"; fi
  [ -n "${ROWDEBUG:-}" ] && { sleep 3; echo "      nets after $name: $(podman network ls --filter label=ao.instance=$INST --format '{{.Name}}' | wc -l)"; }
  held=$(q "select count(*) from ao.runs where card_id=$id and slot_pool is not null"); [ "$held" = 0 ] || fail "$name: a slot is still held"; }
newtest texit 18310; engd; until_t 20 api_up
echo "== T-EXIT: every row of design 4.5 on the walled launcher"
row "0 + verdict pass (the tool call went through the socket)" "r0 s=1"                    adv waiting_gate "" "Gate" ok ""
# row 0 is only green when the verdict really went through the socket: the broker's own record shows one submit_result that succeeded, and the run's result is that call's
[ "$(q "select count(*) from ao.tool_calls tc join ao.runs r on r.id=tc.run_id where r.card_id=$id and tc.tool='submit_result' and tc.status='ok'")" = 1 ] && [ "$(q "select result->>'verdict' from ao.runs where card_id=$id")" = pass ] && pass "0: the verdict went through the broker (one submit_result recorded ok, the run's result is its)" || fail "0: no submit_result of this run is recorded: the row passed without the socket"
row "15 stopped at a cap"                                       "r15 s=1 x=15"             adv blocked AGENT "stopped at a cap" stopped AGENT
row "2 contract error"                                          "r2 s=1 x=2"               adv blocked INFRA "Contract error" failed INFRA
row "10 session missing"                                        "r10 s=1 x=10"             adv blocked INFRA "Session missing" failed INFRA
row "11 auth"                                                   "r11 s=1 x=11"             adv blocked INFRA "Authentication failed with provider placeholder" failed INFRA
row "13 harness crash, retries used up"                         "r13 s=1 x=13"             adv blocked INFRA "retries are used up" failed INFRA
row "137 killed from outside (not OOM): retried, then blocked"  "r137 s=1 fault=partial"   adv blocked INFRA "stopped from outside .exit 137" failed INFRA
row "137 OOM (a real cgroup kill at 128 MB)"                    "r137oom s=1 mem=128m fault=oom" adv blocked INFRA "ran out of memory" failed INFRA
[ "$(q "select count(*) from ao.runs where card_id=$id and limit_hit->>'memory'='true'")" -ge 1 ] && pass "137 OOM: the runs name the memory limit" || fail "137 OOM: limit_hit $(q "select limit_hit from ao.runs where card_id=$id order by id desc limit 1")"
# PAR-231: the limit is read from the counters the harness wrote inside the real container; the run keeps which limit it was
row "13 at the process limit (pids.max 64)"                     "r13pids s=1 pids=64 fault=forks" adv blocked INFRA "retries are used up" failed INFRA
[ "$(q "select count(*) from ao.runs where card_id=$id and limit_hit->>'pids'='true' and limit_hit->>'last_call' like 'shell %'")" -ge 1 ] && pass "13 at the process limit: the runs name the limit and the last started call" || fail "13 at the process limit: limit_hit $(q "select limit_hit from ao.runs where card_id=$id order by id desc limit 1")"
row "13 after a memory kill of a child (128 MB)"                "r13oom s=1 mem=128m fault=oomchild" adv blocked INFRA "retries are used up|ran out of memory" failed INFRA
[ "$(q "select count(*) from ao.runs where card_id=$id and limit_hit->>'memory'='true'")" -ge 1 ] && pass "13 after a memory kill: the runs name the memory limit" || fail "13 after a memory kill: limit_hit $(q "select limit_hit from ao.runs where card_id=$id order by id desc limit 1")"
row "typed verdict could_not_finish: no retry"                  "rcnf s=1 v=could_not_finish" adv blocked AGENT "could not finish" failed AGENT
row "exit 0, no result file"                                    "rnores s=1 noresult" adv blocked AGENT "without a typed result" failed AGENT
# 12: waiting_provider, with the board chip naming the provider and the retry time
id=$(newcard "r12 s=1 x=12"); api "move?card=$id&to=build" >/dev/null; until_t 40 is_state $id waiting_provider
d=$(detail $id); echo "$d" | grep -qE '^Provider waiting: placeholder, retry at [0-9]{2}:[0-9]{2}$' && pass "12 rate limit -> waiting_provider, the chip names the provider and the retry time: $d" || fail "12: state $(st $id): $d"
[ "$(q "select count(*) from ao.runs where card_id=$id and slot_pool is not null")" = 0 ] && pass "12: the slot is released while it waits" || fail "12: slot held"
# 143 with a cancel request
id=$(newcard "r143 s=60"); api "move?card=$id&to=build" >/dev/null; until_t 40 is_state $id running; api "cancel?card=$id" >/dev/null; until_t 40 is_state $id blocked
d=$(detail $id); rs=$(q "select status from ao.runs where card_id=$id order by id desc limit 1"); [ "$rs" = cancelled ] && echo "$d" | grep -qi "cancelled" && pass "143 + cancel -> run cancelled, card: $d" || fail "143 cancel: run $rs, $d"
# the parked row: exit 0 with an open ask_owner question of the run (the agent asked through its socket and ended its turn)
row "exit 0 with an open ask_owner question parks the card"    "rask s=1 tool=ask_owner noresult" adv waiting_owner "" "Waiting for you" parked ""
[ "$(q "select count(*) from ao.runs where card_id=$id and stop_reason='waiting_owner' and slot_pool is null")" = 1 ] && [ "$(q "select count(*) from ao.inbox_items where card_id=$id and kind='question' and status='open'")" = 1 ] && pass "parked: the run says why, its slot is free, the question is open in the Inbox" || fail "parked: stop_reason / inbox"
# every container of these rows is gone, and so is every network and socket directory
# the removal of a container and its network is the engine's after-commit work: on a loaded box it can lag a few seconds, a leak does not go away
none() { [ "$(podman ps -aq --filter label=ao.instance=$INST | wc -l)" = 0 ] && [ "$(podman network ls --filter label=ao.instance=$INST --format '{{.Name}}' | wc -l)" = 0 ]; }
until_t 40 none && pass "no container and no run network is left" || fail "left: $(podman ps -a --filter label=ao.instance=$INST --format '{{.Names}} {{.Status}}' | head -n 3) / $(podman network ls --filter label=ao.instance=$INST --format '{{.Name}}' | head -n 3)"
# the control that makes the rows above mean something: with the broker dead a run does NOT reach its gate, and the engine says why in its history
broker_dead; sleep 1; engd_stop() { killmine 9; }; engd_stop; engd SOCKET_WAIT=2s; until_t 20 api_up
id=$(newcard "rctl s=1"); api "move?card=$id&to=build" >/dev/null; sleep 14
[ "$(st $id)" = waiting_infra ] && grep -qi broker < <(detail $id) && pass "control: with the broker dead the run never starts: the card waits (waiting_infra) and says the broker did not open the socket: $(detail $id)" || fail "control: state $(st $id), detail: $(detail $id)"
cleanup_test
finish

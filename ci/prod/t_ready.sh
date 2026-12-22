#!/usr/bin/env bash
# T-READY (design 10.1, 4.5, production tests 4-6 in the small): nothing starts until it is proven ready, and what is wrong ends the right way. On the walled launcher and the real
# broker with the fake harness's ready verb saying what is wrong: an ENVIRONMENT problem makes the card wait in words (slot released, no attempt spent, no work container) and it goes
# on by itself when the environment is back; a CONFIGURATION problem Blocks it INFRA and Re-run follows the fix; the provider being busy shows the provider and the retry time on the
# chip; the broker being down is an environment problem too (it used to burn the attempts and end as "gave up").
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh; . ci/prod/walls-stack.sh; . ci/prod/lib.sh
fix() { q "update ao.cards set title=regexp_replace(title, ' rp=[a-z]+', '') where id=$1" >/dev/null; }   # the title drives the fake: without rp= the verb says ready
slots() { q "select count(*) from ao.runs where card_id=$1 and slot_pool is not null"; }
# the card is looked at again every 2 s and is "starting" for a moment each time: a check waits for the moment it is waiting with the words, and reads everything else then
waits() { [ "$(st $1)" = "$2" ] && grep -q "$3" < <(detail $1); }
no_work_container() { ! podman container exists "$(cname $1)" && [ "$(q "select count(*) from ao.runs where card_id=$1 and phase='work'")" = 0 ]; }
newtest tready 18314; engd READY_RETRY=2s; until_t 20 api_up
echo "== T-READY: proven ready before the container exists"
id=$(newcard "e1 s=1 rp=env" adv); api "move?card=$id&to=build" >/dev/null; sleep 8
all1() { waits $id waiting_infra "fake environment is not ready" && [ "$(slots $id)" = 0 ] && [ "$(q "select attempts from ao.cards where id=$id")" = 0 ] && no_work_container $id && [ "$(q "select count(*) from ao.runs where card_id=$id")" -ge 2 ]; }
until_t 60 all1 && pass "1. environment problem: waiting_infra in words ($(detail $id)), slot released, no attempt spent, no work container, asked again by itself ($(q "select count(*) from ao.runs where card_id=$id") runs so far)" || fail "1. state $(st $id) detail '$(detail $id)' slots $(slots $id) runs $(q "select count(*) from ao.runs where card_id=$id")"
fix $id; until_t 60 is_state $id waiting_gate && pass "1. the environment is back: the card goes on by itself to its gate" || fail "1. after the fix: $(st $id): $(detail $id)"
id=$(newcard "e2 s=1 rp=cfg" adv); api "move?card=$id&to=build" >/dev/null; until_t 60 is_state $id blocked
d=$(detail $id); [ "$(q "select blocked_tag from ao.cards where id=$id")" = INFRA ] && echo "$d" | grep -q "fake configuration is wrong" && no_work_container $id && pass "2. configuration problem: Blocked INFRA in words ($d), no work container" || fail "2. $(st $id) '$d'"
fix $id; api "rerun?card=$id" >/dev/null; until_t 60 is_state $id waiting_gate && pass "2. Re-run after the fix passes" || fail "2. after Re-run: $(st $id): $(detail $id)"
id=$(newcard "e3 s=1 rp=prov" adv); api "move?card=$id&to=build" >/dev/null; until_t 60 is_state $id waiting_provider; d=$(detail $id)
echo "$d" | grep -qE '^Provider waiting: placeholder, retry at [0-9]{2}:[0-9]{2}$' && [ "$(slots $id)" = 0 ] && pass "3. provider busy: waiting_provider, the chip names the provider and the time ($d), slot released" || fail "3. $(st $id) '$d'"
fix $id; until_t 90 is_state $id waiting_gate && pass "3. the provider is back: the card resumes by itself" || fail "3. after the fix: $(st $id): $(detail $id)"
# the broker down: an environment problem; the attempts are not spent
broker_dead; sleep 1; killmine 9; engd SOCKET_WAIT=2s READY_RETRY=2s; until_t 20 api_up
id=$(newcard "e4 s=1" adv); api "move?card=$id&to=build" >/dev/null; sleep 14
all4() { waits $id waiting_infra "roker" && [ "$(q "select count(*) from ao.history where card_id=$id and action='engine.attempt_failed'")" = 0 ]; }
until_t 30 all4 && pass "4. the broker is down: the card waits ($(detail $id)), no attempt failed, and it did not give up after more than three tries' time" || fail "4. $(st $id) '$(detail $id)' attempt_failed rows: $(q "select count(*) from ao.history where card_id=$id and action='engine.attempt_failed'")"
broker_up; until_t 90 is_state $id waiting_gate && pass "4. the broker is back: the card reaches its gate by itself" || fail "4. after the broker is back: $(st $id): $(detail $id)"
cleanup_test
finish

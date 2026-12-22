#!/usr/bin/env bash
# T-VERDICT (slice 2 finding 1): a report must be true. The verdict of a run is what its agent told the broker through submit_result (design 6.6); a result.json in the outbox
# is the harness's own report and carries none (design 8.1). Real flow on the walled launcher and the real broker with the fake harness doing what an agent does: it calls
# submit_result over its socket, and for some rows ALSO writes a result.json that claims something else. The card must follow what was submitted; a file must never stand in for it.
# Until M5.2's nudge (one `deliver` asking the agent to submit), exit 0 with nothing submitted is Blocked AGENT with words.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh; . ci/prod/walls-stack.sh; . ci/prod/lib.sh
runres() { q "select coalesce(result->>'verdict','-') from ao.runs where card_id=$1 order by id desc limit 1"; }
subm() { q "select count(*) from ao.tool_calls tc join ao.runs r on r.id=tc.run_id where r.card_id=$1 and tc.tool='submit_result' and tc.status='ok'"; }
newtest tverdict 18312; engd; until_t 20 api_up
echo "== T-VERDICT: the verdict comes from the broker's record and from nothing else"
# 1. the agent submits pass; result.json is stats only (the shape of every real harness): the card moves on
id=$(newcard "v1 s=1" adv); api "move?card=$id&to=build" >/dev/null; until_t 60 is_state $id waiting_gate
[ "$(st $id)" = waiting_gate ] && [ "$(runres $id)" = pass ] && [ "$(subm $id)" = 1 ] && pass "1. submit_result(pass) through the socket, a result.json with no verdict: the card reached its gate, the run's result is the submitted one" || fail "1. state $(st $id) result $(runres $id) submitted $(subm $id): $(detail $id)"
# 2. the agent submits could_not_finish, the file claims pass: Blocked AGENT, never the gate
id=$(newcard "v2 s=1 v=could_not_finish fv=pass" adv); api "move?card=$id&to=build" >/dev/null; until_t 60 is_state $id blocked
d=$(detail $id); [ "$(st $id)" = blocked ] && echo "$d" | grep -q "could not finish" && [ "$(runres $id)" = could_not_finish ] && pass "2. could_not_finish submitted, the file says pass: Blocked, the run keeps what was submitted ($d)" || fail "2. state $(st $id) result $(runres $id): $d"
# 3. the agent submits bug, the file says pass: the run's record says bug (the QA condition of a graph routes on it), and the history says it
id=$(newcard "v3 s=1 v=bug fv=pass" adv); api "move?card=$id&to=build" >/dev/null; until_t 60 is_state $id waiting_gate
h=$(q "select count(*) from ao.history where card_id=$id and summary like '% finished: bug'")
[ "$(runres $id)" = bug ] && [ "$h" = 1 ] && pass "3. bug submitted, the file says pass: the run's result and the history say bug" || fail "3. result $(runres $id), history rows saying bug: $h"
# 4. the agent never submits; the file claims pass; exit 0: no verdict was given, so the card is Blocked AGENT in words (the nudge arrives with M5.2)
id=$(newcard "v4 s=1 nosubmit fv=pass" adv); api "move?card=$id&to=build" >/dev/null; until_t 60 is_state $id blocked
d=$(detail $id); [ "$(st $id)" = blocked ] && echo "$d" | grep -q "without a typed result" && [ "$(subm $id)" = 0 ] && pass "4. nothing submitted, the file claims pass: Blocked AGENT, not the gate ($d)" || fail "4. state $(st $id) submitted $(subm $id): $d"
cleanup_test
finish

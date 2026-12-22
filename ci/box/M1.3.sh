#!/usr/bin/env bash
# M1.3 acceptance, production half, as root on the box: build, harness contract test, deploy (migrate, seed, step image), then a READ-ONLY look at the deployed app through the
# tailnet address as the machine user ci-tester (role member): sign in, load the pages, settle check, auth checks. Nothing here creates or moves a card: the owner's instance is not a
# test bed (review R11); the mutating browser suites run on the CI instance. Never prints a password.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh
. $REL/ops/main-only.sh; main_release_or_refuse $REL "the M1.3 root half (it deploys)" || exit 1
exec > >(tee /tmp/m13-box.log) 2>&1
PORTAL=$(tailscale ip -4 | head -n 1):8310; SECRET=services/ci/tester-login; PWOUT=/srv/ao_ci/data/pwout
echo "== 1. build, contract test, deploy"
as ao_ci CI_LOCKED=$CI_LOCKED bash -c "cd $SRC && ci/run.sh" >/tmp/m13-build.log 2>&1 && pass "ci/run.sh green before deploy (lint, unit tests, gates)" || { fail "build"; tail -n 8 /tmp/m13-build.log; }
as ao_ci bash -c "cd $SRC && ci/harness-contract/run.sh harness/fake" >/tmp/m13-contract.log 2>&1 && pass "the fake harness passed its contract test on this tree" || { fail "contract test"; tail -n 5 /tmp/m13-contract.log; }
CONTRACT_OK=1 bash $REL/ops/deploy.sh 2>&1 | sed 's/^/   /' | tail -n 8
sleep 3
[ "$(systemctl is-active ao.service)" = active ] && pass "ao.service is active" || fail "service not active"
r1=$(curl -fsS http://127.0.0.1:8310/healthz | jq -r .revision); r3=$(cat $REL/REVISION); [ "$r1" = "$r3" ] && [ "$r1" != unknown ] && pass "the running app is revision $r1 = the release" || fail "revision: running $r1 source $r3"
curl -fsS http://127.0.0.1:8310/healthz | jq -e '.engine.loop_age_s < 10' >/dev/null && pass "/healthz: the engine loop is alive ($(curl -fsS http://127.0.0.1:8310/healthz | jq -c .engine))" || fail "engine loop"
[ "$(pgsu -d agent_orchestrator -c "select count(*) from ao.projects")" -ge 2 ] && [ "$(pgsu -d agent_orchestrator -c "select count(*) from ao.harness_versions where name='fake' and contract_ok_at is not null and is_current")" = 1 ] && pass "two projects seeded; the fake harness is current and has its contract result" || fail "seed state"
echo "== 2. the machine login for the browser test (read through ao-broker, never printed)"
bt=$(role_token broker); pwv=$(bao_read "$bt" agent_orchestrator $SECRET password)
[ -n "$pwv" ] && pass "agent_orchestrator/$SECRET holds the login" || fail "tester login missing"
printf '%s\n' "$pwv" | as ao_app bash -c 'cd /srv/ao_app && ./bin/ao admin set-password ci-tester --role member' | sed 's/^/   /'
echo "== 3. the deployed app, read only (review R11): the owner's instance is looked at, never exercised. Every test that creates, moves or approves a card runs on the CI instance (ci/features/cards/board.sh)"
as ao_ci bash -c "cd $SRC && ci/stack up playwright" >/dev/null 2>&1; as ao_ci bash -c "rm -f ${PWOUT:?}/*.png"
# history rows of kind auth are the sign-ins themselves; every other kind is something done to a card
state() { echo "$(pgsu -d agent_orchestrator -c "select count(*) from ao.cards")/$(pgsu -d agent_orchestrator -c "select count(*) from ao.history where kind<>'auth'")/$(pgsu -d agent_orchestrator -c "select count(*) from ao.inbox_items")/$(pgsu -d agent_orchestrator -c "select count(*) from ao.decisions")"; }
before=$(state)
for BR in chromium firefox webkit; do
  ( cd / && export PASSWORD="$pwv" BASE=http://$PORTAL LOGIN=ci-tester BROWSER=$BR SCRIPT=new; sudo --preserve-env=PASSWORD,BASE,LOGIN,BROWSER,SCRIPT -u ao_ci -H env XDG_RUNTIME_DIR=/run/user/$(id -u ao_ci) $SRC/ci/pw/run.sh t_smoke.js ) 2>&1 | sed 's/^/   /' > /tmp/m13-smoke-$BR.log; head -n 1 /tmp/m13-smoke-$BR.log
  grep -q 'ITEM RESULT: ALL PASS' /tmp/m13-smoke-$BR.log && pass "$BR: t_smoke.js against $PORTAL (deployed app, ci-tester): signs in, board, card and Inbox load, no console error, no overflow" || { fail "$BR: smoke against production"; grep FAIL /tmp/m13-smoke-$BR.log; }
  ( cd / && export PASSWORD="$pwv" BASE=http://$PORTAL LOGIN=ci-tester BROWSER=$BR SCRIPT=new; sudo --preserve-env=PASSWORD,BASE,LOGIN,BROWSER,SCRIPT -u ao_ci -H env XDG_RUNTIME_DIR=/run/user/$(id -u ao_ci) $SRC/ci/pw/run.sh t_settle.js ) 2>&1 | sed 's/^/   /' > /tmp/m13-settle-$BR.log
  grep -q "SETTLE OK in $BR" /tmp/m13-settle-$BR.log && pass "$BR: the deployed board settles after load (answers, no endless DOM mutation)" || { fail "$BR: the deployed board does not settle"; grep FAIL /tmp/m13-settle-$BR.log; }
done
( cd / && export PASSWORD="$pwv" BASE=http://$PORTAL LOGIN=ci-tester BROWSER=chromium; sudo --preserve-env=PASSWORD,BASE,LOGIN,BROWSER -u ao_ci -H env XDG_RUNTIME_DIR=/run/user/$(id -u ao_ci) $SRC/ci/pw/run.sh t_auth.js ) 2>&1 | sed 's/^/   /' > /tmp/m13-auth.log
grep -q 'ITEM RESULT: ALL PASS' /tmp/m13-auth.log && pass "t_auth.js against the deployed app: all green (it creates no card)" || { fail "t_auth.js against production"; grep FAIL /tmp/m13-auth.log; }
after=$(state)
[ "$before" = "$after" ] && pass "the owner's instance gained no card, no history row of a card, no Inbox item and no Decision from this item (cards/history/inbox/decisions $before)" || fail "this item changed the owner's instance: $before -> $after"
as ao_ci bash -c "cd $SRC && ci/pw/run.sh mockshot.js" >/dev/null 2>&1 && pass "mockup reference screenshots (mock-*.png) next to the app's in the CI user's pwout directory" || fail "mockshot"
as ao_ci bash -c "ls $PWOUT/*.png" | sed 's/^/   /'
echo "== 4. no secret in output"
secret_in "$pwv" -q /tmp/m13-box.log /tmp/m13-smoke-*.log /tmp/m13-settle-*.log /tmp/m13-build.log /tmp/m13-auth.log && fail "password found in output" || pass "tester password appears in none of this item's output"
journalctl -u ao.service --since '-15 min' 2>/dev/null | secret_in "$pwv" -q && fail "password in the journal" || pass "password not in the app's journal"
unset pwv
finish

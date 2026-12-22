#!/usr/bin/env bash
# cards-ui, the board (formerly M1.3, with the old auth item M0.3 merged in) on the CI instance (127.0.0.1:8411, own database, real podman step containers): the board, the card page, the Inbox, in a real browser at 1440 and 375,
# mouse and touch; raw POSTs; SSE across a server restart. The production half is ci/box/M1.3.sh. Then the mockup reference screenshots (looked at by a person).
# Every GUI suite runs in all three engines of the pinned Playwright image (ops/pins.txt): Chromium (new headless, the engine of Chrome), Firefox and WebKit, each on a FRESH database.
# The settle check (t_settle.js) runs first in each, on the current script and on the script that froze the owner's Chrome: it must pass on the first and fail on the second.
set -uo pipefail; cd "$(dirname "$0")/../../.."
# The product as deployed: the walled launcher, the broker, the run networks, the shared proxy (ci/prod/m3lib.sh, as M3.2, M5.6 and M6.2 use it). A card moved to Build starts a real walled step
# container of the fake harness (harness/fake, seeded below) that calls the broker, and the board shows that run.
DB=ao_ci_m13; PORT=8411; RD=/srv/ao_ci/data/m13; INST=ao-ci-m13; NETFIRST=191; NETLAST=200
export BASE=http://127.0.0.1:$PORT LOGIN=uitest; PWOUT=/srv/ao_ci/data/pwout; LOG=$RD/serve.log
. ci/prod/m3lib.sh; trap m3_cleanup EXIT
mkdir -p "$PWOUT"
wait_up() { for i in $(seq 1 40); do curl -fsS $BASE/healthz >/dev/null 2>&1 && return 0; sleep 0.5; done; return 1; }
# fresh database, seed, owner and one member, the broker and the walled app up (m3_boot; the app is killed by its own pid file, never by a name pattern: the owner's instance runs the same binary name on this box)
fresh() {
  m3_cleanup
  expect_ok "the contract test passes for the fake harness (the seed registers it as usable only after that)" ci/harness-contract/run.sh harness/fake
  m3_boot
  # uitest is the CI instance's owner-role login (only the owner role passes a gate, design 12); member1 is a member, for t_roles.js. Production's ci-tester stays a member (ci/box/M1.3.sh).
  export MEMBER_LOGIN=member1 MEMBER_PASSWORD="$(openssl rand -base64 24)"
  printf '%s\n' "$MEMBER_PASSWORD" | bin/ao admin set-password member1 --role member >/dev/null 2>&1 && pass "test user member1 (role member) created on stdin" || fail "set-password member1"
}
expect_ok "pinned Playwright stack is up (image by digest, playwright-core $PW_CORE_VERSION)" ci/stack need playwright
ci/stack check playwright | sed 's/^/      /'
# seed idempotence is checked once, on the first database
fresh
first=$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) from ao.workflow_versions")
bin/ao seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$PWD/harness/fake" --contract-ok >/dev/null 2>&1
[ "$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) from ao.workflow_versions")" = "$first" ] && [ "$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) from ao.cards")" = 3 ] && pass "a second ao seed changes nothing (idempotent: $first workflow versions, 3 sample cards)" || fail "seed is not idempotent"
[ "$(jq -r '.env.image_ref + "@" + .env.image_digest' seed/base.json)" = "$IMG_ALPINE" ] && ! grep -q @ < <(jq -r .env.image_ref seed/base.json) && pass "the step image in seed/base.json (a ref with no digest, and its digest apart) is the image pinned in ops/pins.txt" || fail "seed image differs from ops/pins.txt"
curl -fsS $BASE/healthz | sed 's/^/      healthz: /' | head -n 1
curl -fsS $BASE/healthz | jq -e '.engine.loop_age_s < 10 and .ok' >/dev/null && pass "/healthz reports the engine loop age" || fail "healthz engine"
FROZE=""
for BR in ${BROWSERS:-chromium firefox webkit}; do   # BROWSERS=chromium for a quick run while developing; the gate (ci/run-all, slice-end) runs all three
  export BROWSER=$BR
  echo "== browser $BR"
  [ "$BR" = chromium ] || fresh   # the first database is already fresh
  rm -f "${PWOUT:?}"/restart.* "${PWOUT:?}"/*.png
  # the settle check, on the current script and on the script that froze the owner's Chrome
  SCRIPT=new ci/pw/run.sh t_settle.js > /srv/ao_ci/data/out-m13-settle-$BR.log 2>&1; sed -n '1p' /srv/ao_ci/data/out-m13-settle-$BR.log | sed 's/^/      /'
  grep -q "SETTLE OK in $BR" /srv/ao_ci/data/out-m13-settle-$BR.log && pass "$BR: the board settles after load on the current script (answers, and no DOM mutation in a quiet window, 1440 and 375, also after a resize)" || { fail "$BR: the page does not settle"; grep FAIL /srv/ao_ci/data/out-m13-settle-$BR.log | sed 's/^/      /'; }
  SCRIPT=old ci/pw/run.sh t_settle.js > /srv/ao_ci/data/out-m13-settle-old-$BR.log 2>&1
  if grep -q "SETTLE FAILED in $BR" /srv/ao_ci/data/out-m13-settle-old-$BR.log; then FROZE="$FROZE $BR"; pass "$BR: the same check FAILS on the script that froze the owner's Chrome ($(grep -m1 FAIL /srv/ao_ci/data/out-m13-settle-old-$BR.log | cut -c7-120))"; else echo "      $BR: did not freeze on the old script"; fi
  # the restart handshake: the browser test asks, this loop kills the server, writes three lines while it is down, starts it again
  ( for _ in $(seq 1 1500); do [ -f "$PWOUT/restart.req" ] && break; sleep 0.2; done; [ -f "$PWOUT/restart.req" ] || exit 0   # gives up after 5 minutes: a stale loop must never fire in a later run
    kill -9 $(cat $RD/serve.pid) 2>/dev/null; sleep 1
    card=$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select c.id from ao.cards c where c.state='done' order by c.id desc limit 1")
    for n in 1 2 3; do psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "insert into ao.history(actor_id,kind,action,project_id,card_id,summary) select (select id from ao.actors where name='tester'),'comment','card.comment',project_id,id,'written while down $n' from ao.cards where id=$card" >/dev/null; sleep 0.2; done
    sleep 3; m3_serve; wait_up; touch "$PWOUT/restart.done" ) &
  hs=$!
  ci/pw/run.sh t_board.js 2>&1 | tee /srv/ao_ci/data/out-m13-pw-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-m13-pw-$BR.log && pass "$BR: Playwright t_board.js: every check of the board, card and Inbox green" || fail "$BR: Playwright t_board.js"
  kill $hs 2>/dev/null   # the handshake loop dies with its browser pass
  psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "update ao.projects set wip_limit=5, review_rounds=1 where slug='demo'" >/dev/null   # the earlier browser passes leave cards in Build; t_roles needs a free place and a cap of one send-back round (it goes past it)
  ci/pw/run.sh t_roles.js > /srv/ao_ci/data/out-m13-roles-$BR.log 2>&1; grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-m13-roles-$BR.log && pass "$BR: t_roles.js: a member sees no Approve and a raw approve is 403; the owner still approves (design 12)" || { fail "$BR: t_roles.js"; grep FAIL /srv/ao_ci/data/out-m13-roles-$BR.log | head -n 5 | sed 's/^/      /'; }
  ci/pw/run.sh t_auth.js > /srv/ao_ci/data/out-m13-auth-$BR.log 2>&1; grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-m13-auth-$BR.log && pass "$BR: t_auth.js still green on the new shell (login, sessions, CSP, SSE 401, rate limit, Origin)" || { fail "$BR: t_auth.js"; grep FAIL /srv/ao_ci/data/out-m13-auth-$BR.log | sed 's/^/      /'; }
  ci/pw/run.sh t_auth.js > /srv/ao_ci/data/out-m13-auth2-$BR.log 2>&1; grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-m13-auth2-$BR.log && pass "$BR: t_auth.js again, at once, on the same instance: green (a run owns its login; the 5-failure window of the run before cannot trip it)" || { fail "$BR: t_auth.js on a second run (the limiter kept state from the first)"; grep FAIL /srv/ao_ci/data/out-m13-auth2-$BR.log | head -n 4; }
  ci/pw/run.sh t_modals.js > /srv/ao_ci/data/out-m13-modals-$BR.log 2>&1; grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-m13-modals-$BR.log && pass "$BR: every overlay has the mockup's box and type (t_modals.js)" || { fail "$BR: t_modals.js"; grep FAIL /srv/ao_ci/data/out-m13-modals-$BR.log | sed 's/^/      /'; }
  secret_in "$PASSWORD" -q $LOG && fail "$BR: password in the server log" || pass "$BR: password not in the server log"
  echo "      blocked cards after the run: $(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) from ao.cards where state='blocked'")"
  mkdir -p /srv/ao_ci/data/pwshots-$BR; cp "$PWOUT"/*.png /srv/ao_ci/data/pwshots-$BR/ 2>/dev/null
done
# auth on the last browser's instance (merged from the old auth item, which ran t_auth.js on an instance of its own; t_auth.js runs above in every browser)
printf 'short\n' | bin/ao admin set-password nobody >/dev/null 2>&1 && fail "short password accepted" || pass "a password under 12 characters is refused"
n=$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) from ao.history where summary like '%'||'$PASSWORD'||'%'"); [ "$n" = 0 ] && pass "password not in history" || fail "password in history"
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select action, count(*) from ao.history where kind='auth' group by 1 order by 1" | sed 's/^/      history: /'
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) filter (where revoked_at is not null), count(*) from ao.auth_sessions" | sed 's/^/      sessions revoked|total: /'
h=$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select password_hash from ao.users where login='$LOGIN'"); case "$h" in '$argon2id$'*) pass "only an argon2id hash is stored";; *) fail "hash format";; esac
spid=$(cat $RD/serve.pid); kill -TERM $spid; for i in 1 2 3 4 5 6 7 8 9 10; do kill -0 $spid 2>/dev/null || break; sleep 0.5; done
kill -0 $spid 2>/dev/null && { fail "serve did not exit on SIGTERM"; kill -9 $spid; } || pass "serve exits on SIGTERM"
[ -n "$FROZE" ] && pass "the freeze reproduces on the old script in:$FROZE (the settle check can fail; the 23-month-old Chromium 131 did not freeze)" || fail "the old script froze none of the browsers: the settle check is not proven to fail"
m3_cleanup
ci/pw/run.sh mockshot.js >/dev/null 2>&1 && pass "mockup reference screenshots rendered (mock-*.png in $PWOUT) for the side-by-side look" || fail "mockshot"
finish

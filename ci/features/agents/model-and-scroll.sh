#!/usr/bin/env bash
# FN-ui1 on the CI box: the main pane scrolls (ci/pw/t_scroll.js, 1440 and 375 px), Decisions > Decided among the pages.
# Item 5 (ci/pw/t_agentmodel.js): the agent config's model list follows the provider; a second provider with models of its own is seeded here.
# Plain `ao serve` on its own database, six decided Decisions seeded. BROWSERS=chromium for a quick run.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh; . ops/pins.txt
DB=ao_ci_ui1; PORT=8449; RD=/srv/ao_ci/data/ui1; export BASE=http://127.0.0.1:$PORT LOGIN=uitest
cleanup() { [ -f $RD/serve.pid ] && kill -TERM $(cat $RD/serve.pid) 2>/dev/null; ci_db_drop $DB; }
trap cleanup EXIT
export XDG_RUNTIME_DIR=/run/user/$(id -u)
go build -o bin/ ./cmd/... || { fail "build"; finish; exit; }
mkdir -p $RD; find $RD -mindepth 1 -delete; ci/stack need pg playwright >/dev/null 2>&1
expect_ok "fresh CI database" ci_db_new $DB
export AO_DSN="$(ci_dsn $DB)"
expect_ok "ao seed" bin/ao seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$PWD/harness/fake" --contract-ok
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "insert into ao.decisions(idempotency_key,project_id,card_id,kind,title,why,options,status,chosen,raised_by,decided_at) select 'ui1-'||g, c.project_id, c.id, 'choice', 'Which way for step '||g||'?', 'The agent asked, and the owner picked one of the two.', '[\"a\",\"b\"]', 'decided', 'a', (select min(id) from ao.actors), now() - (g||' hours')::interval from ao.cards c, generate_series(1,6) g where c.id=(select min(id) from ao.cards)" >/dev/null
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "insert into ao.providers(name,wire,base_url,auth) values ('ui1-alt','openai','http://127.0.0.1:1/alt','none'); insert into ao.provider_models(provider_id,model) select p.id,m from ao.providers p, unnest(array['ui1-alt-a','ui1-alt-b']) m where p.name='ui1-alt'; insert into ao.provider_models(provider_id,model) select id,'ui1-ph-2' from ao.providers where name='placeholder' on conflict do nothing" >/dev/null
export PASSWORD="$(openssl rand -base64 24)"; printf '%s\n' "$PASSWORD" | bin/ao admin set-password uitest --role owner >/dev/null 2>&1 && pass "owner-role test login created on stdin" || fail "set-password"
AO_LISTEN=127.0.0.1:$PORT AO_RUNDIR=$RD/runs AO_ARTIFACTS=$RD/art setsid nohup bin/ao serve >> $RD/serve.log 2>&1 < /dev/null & echo $! > $RD/serve.pid
for i in $(seq 1 40); do curl -fsS $BASE/healthz >/dev/null 2>&1 && break; sleep 0.5; done; curl -fsS $BASE/healthz >/dev/null 2>&1 && pass "ao serve is up" || { fail "serve did not start"; tail -n 5 $RD/serve.log; }
for BR in ${BROWSERS:-chromium firefox webkit}; do
  export BROWSER=$BR
  ci/pw/run.sh t_scroll.js 2>&1 | tee /srv/ao_ci/data/out-scroll-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-scroll-$BR.log && pass "$BR: t_scroll.js" || fail "$BR: t_scroll.js"
  ci/pw/run.sh t_agentmodel.js 2>&1 | tee /srv/ao_ci/data/out-agentmodel-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-agentmodel-$BR.log && pass "$BR: t_agentmodel.js" || fail "$BR: t_agentmodel.js"
done
finish

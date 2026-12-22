#!/usr/bin/env bash
# FN-envui on the CI box: the Environment page's secret list in a real browser (ci/pw/t_envui.js): a real click ticks the checkbox, names are readable, and only the secrets the project may give a run
# are listed (own and shared; not another project's, not connector-only). Plain `ao serve` on its own database: the page needs no broker and no walls. BROWSERS=chromium for a quick run.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh; . ops/pins.txt
DB=ao_ci_envui; PORT=8447; RD=/srv/ao_ci/data/envui; export BASE=http://127.0.0.1:$PORT LOGIN=uitest
cleanup() { [ -f $RD/serve.pid ] && kill -TERM $(cat $RD/serve.pid) 2>/dev/null; ci_db_drop $DB; }
trap cleanup EXIT
export XDG_RUNTIME_DIR=/run/user/$(id -u)
go build -o bin/ ./cmd/... || { fail "build"; finish; exit; }
mkdir -p $RD; find $RD -mindepth 1 -delete; ci/stack need pg playwright >/dev/null 2>&1
expect_ok "fresh CI database" ci_db_new $DB
export AO_DSN="$(ci_dsn $DB)"
expect_ok "ao seed" bin/ao seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$PWD/harness/fake" --contract-ok
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "insert into ao.secret_refs(name,bao_path,bao_field,connector_only,kind) values ('envui-own','projects/demo/own','v',false,'file'),('envui-shared','shared/one','v',false,'file'),('envui-other','projects/other/own','v',false,'file'),('envui-conn','projects/demo/ssh','k',true,'file'),('projects/demo/site-login/username','projects/demo/site-login','username',false,'tool'),('projects/demo/site-login/password','projects/demo/site-login','password',false,'tool')" >/dev/null
export PASSWORD="$(openssl rand -base64 24)"; printf '%s\n' "$PASSWORD" | bin/ao admin set-password uitest --role owner >/dev/null 2>&1 && pass "owner-role test login created on stdin" || fail "set-password"
AO_LISTEN=127.0.0.1:$PORT AO_RUNDIR=$RD/runs AO_ARTIFACTS=$RD/art setsid nohup bin/ao serve >> $RD/serve.log 2>&1 < /dev/null & echo $! > $RD/serve.pid
for i in $(seq 1 40); do curl -fsS $BASE/healthz >/dev/null 2>&1 && break; sleep 0.5; done; curl -fsS $BASE/healthz >/dev/null 2>&1 && pass "ao serve is up" || { fail "serve did not start"; tail -n 5 $RD/serve.log; }
# R3-4: a Blocked card with a decision and a Build card that waits for an owner answer, to see their buttons at 375 px (ci/pw/t_phoneboard.js)
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "update ao.cards set state='blocked', blocked_tag='OWNER', state_detail='spec needs a person' where id=(select max(c.id) from ao.cards c join ao.projects p on p.id=c.project_id where p.slug='demo')" >/dev/null
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "update ao.cards set state='waiting_owner', stage_key='build', state_detail='Waiting for you: an answer' where id=(select max(c.id) from ao.cards c join ao.projects p on p.id=c.project_id where p.slug='demo' and c.state<>'blocked')" >/dev/null
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "insert into ao.inbox_items(idempotency_key,kind,card_id,from_actor,title) select 'r3-'||c.state, case c.state when 'blocked' then 'decision' else 'question' end, c.id, (select min(id) from ao.actors), 'r3 waits' from ao.cards c where c.state in ('blocked','waiting_owner')" >/dev/null
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "$(asks_slot_sql demo probe)" >/dev/null   # the Environment page offers a tool-server slot for each name the workflow asks for: software asks for probe (target is answered by the project's targets)
for BR in ${BROWSERS:-chromium firefox webkit}; do
  export BROWSER=$BR
  ci/pw/run.sh t_envui.js 2>&1 | tee /srv/ao_ci/data/out-envui-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-envui-$BR.log && pass "$BR: t_envui.js" || fail "$BR: t_envui.js"
  # M4 PR 3: the Environment form shows every part a run gets, picks slots from a list, and one Save is one version (ci/pw/t_envform.js)
  ci/pw/run.sh t_envform.js 2>&1 | tee /srv/ao_ci/data/out-envform-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-envform-$BR.log && pass "$BR: t_envform.js" || fail "$BR: t_envform.js"
  ci/pw/run.sh t_phoneboard.js 2>&1 | tee /srv/ao_ci/data/out-phoneboard-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-phoneboard-$BR.log && pass "$BR: t_phoneboard.js" || fail "$BR: t_phoneboard.js"
  # R2-1: a basic-auth server added on Integrations, Tool servers holds the user secret and the credential, both the project's own
  ci/pw/run.sh t_mcpform.js 2>&1 | tee /srv/ao_ci/data/out-mcpform-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-mcpform-$BR.log && pass "$BR: t_mcpform.js" || fail "$BR: t_mcpform.js"
  [ "$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) from ao.mcp_servers m join ao.secret_refs u on u.id=m.user_secret_ref_id join ao.secret_refs c on c.id=m.rw_secret_ref_id where m.name='sitepw' and m.auth_scheme='basic' and u.bao_field='username' and c.bao_field='password'")" = 1 ] && pass "$BR: the row holds auth basic, the username ref and the password ref" || fail "$BR: the sitepw row"
  # R3-1: the form lists the tool names the gateway saw at a run's tools/list (three ao.mcp_tools rows stand in for that run here; the gateway's own recording is proved in pkg/broker/target_test.go) and classes them
  psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "insert into ao.mcp_tools(server_id,name) select id,n from ao.mcp_servers, unnest(array['get_page','update_page','brand_new_tool']) n where name='sitepw'" >/dev/null
  ci/pw/run.sh t_mcptools.js 2>&1 | tee /srv/ao_ci/data/out-mcptools-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-mcptools-$BR.log && pass "$BR: t_mcptools.js" || fail "$BR: t_mcptools.js"
  [ "$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select string_agg(t.name||'='||t.class, ',' order by t.name) from ao.mcp_tools t join ao.mcp_servers m on m.id=t.server_id where m.name='sitepw'")" = "brand_new_tool=write,get_page=read,update_page=write" ] && pass "$BR: the saved classes are in ao.mcp_tools" || fail "$BR: the classes in ao.mcp_tools"
  psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "delete from ao.mcp_tools where server_id=(select id from ao.mcp_servers where name='sitepw')" >/dev/null
  psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "$(slots_sql true "slots-'probe'")" >/dev/null; psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "delete from ao.mcp_servers where name='sitepw'" >/dev/null
done
# fn-r5b: the Blocked card's question is answered (a choice Decision decided, its Inbox item resolved); the card stays Blocked, and its tile says the answer is recorded beside Re-run (ci/pw/t_answered.js)
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "update ao.inbox_items set status='resolved', resolved_at=now(), answer='a' where kind='decision' and status='open' and card_id=(select id from ao.cards where state='blocked' order by id desc limit 1)" >/dev/null
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "insert into ao.decisions(idempotency_key,project_id,card_id,kind,title,options,status,chosen,raised_by,decided_by,decided_at) select 'r5b-answered',c.project_id,c.id,'choice','Proceed with HTTP checks?','[\"a\",\"b\"]','decided','a',(select min(id) from ao.actors),(select min(id) from ao.actors),now() from ao.cards c where c.state='blocked' order by c.id desc limit 1" >/dev/null
export BROWSER=chromium
ci/pw/run.sh t_answered.js 2>&1 | tee /srv/ao_ci/data/out-answered.log | sed 's/^/      /'
grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-answered.log && pass "chromium: t_answered.js" || fail "chromium: t_answered.js"
finish

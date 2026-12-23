#!/usr/bin/env bash
# ui-pass 2026-11-20 on the CI box: no screen is wider than the window (ci/pw/t_overflow.js). Every sidebar screen, the pages they link to and the pages those link to, at 1440 and 390 px:
# the document and the main pane never scroll sideways, no element's content runs out of its box, no linked page is dead. Plain `ao serve` with the broker and a stand-in vault (the
# Credentials page lists values' versions and its Rotate forms only with a vault), on its own database. The fixture holds what made the screens overflow on production: the seeded stdio
# tool server's long command, credentials of every class with a long name and two fields, a failed run with a long unbreakable reason, and each project's memory binding (its Memory tab).
# BROWSERS=chromium for a quick run.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh; . ops/pins.txt
DB=ao_ci_overflow; PORT=8451; VPORT=8221; RD=/srv/ao_ci/data/overflow; export BASE=http://127.0.0.1:$PORT LOGIN=uitest
cleanup() { for f in serve broker vault; do [ -f $RD/$f.pid ] && kill -TERM $(cat $RD/$f.pid) 2>/dev/null; done; ci_db_drop $DB; }
trap cleanup EXIT
export XDG_RUNTIME_DIR=/run/user/$(id -u)
go build -o bin/ ./cmd/... || { fail "build"; finish; exit; }
mkdir -p $RD/bao; find $RD -mindepth 1 -maxdepth 1 ! -name bao -delete; ci/stack need pg playwright >/dev/null 2>&1
expect_ok "fresh CI database" ci_db_new $DB
export AO_DSN="$(ci_dsn $DB)"
expect_ok "ao seed" bin/ao seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$PWD/harness/fake" --contract-ok
for f in broker-role-id broker-secret-id writer-role-id writer-secret-id; do echo stand-in > $RD/bao/$f; done
FAKE_VAULT_WRITABLE=1 setsid nohup python3 ci/fake/vault.py $VPORT >> $RD/vault.log 2>&1 < /dev/null & echo $! > $RD/vault.pid
env AO_DSN="$AO_DSN" AO_ADMIN_SOCK=$RD/admin.sock AO_BAO_ADDR=http://127.0.0.1:$VPORT AO_BAO_DIR=$RD/bao setsid nohup bin/ao-broker >> $RD/broker.log 2>&1 < /dev/null & echo $! > $RD/broker.pid
for i in $(seq 1 30); do [ -S $RD/admin.sock ] && break; sleep 0.5; done; [ -S $RD/admin.sock ] && pass "the broker is up" || fail "broker did not start"
export PASSWORD="$(openssl rand -base64 24)"; printf '%s\n' "$PASSWORD" | bin/ao admin set-password uitest --role owner >/dev/null 2>&1 && pass "owner-role test login created on stdin" || fail "set-password"
# the host's check is the fixture's, never this machine's (2026-12-23: a kernel update of the CI box made this test red): red, with the longest package name that check has named
printf '{"at":"%s","ok":false,"checks":[{"name":"updates","ok":false,"detail":"2 package(s) to upgrade: linux-main-modules-v4l2loopback-7.0.0-56-generic linux-image-virtual"}]}\n' "$(date -u +%FT%TZ)" > $RD/boxcheck.json
AO_BOXCHECK_STATUS=$RD/boxcheck.json AO_LISTEN=127.0.0.1:$PORT AO_ADMIN_SOCK=$RD/admin.sock AO_RUNDIR=$RD/runs AO_ARTIFACTS=$RD/art setsid nohup bin/ao serve >> $RD/serve.log 2>&1 < /dev/null & echo $! > $RD/serve.pid
for i in $(seq 1 40); do curl -fsS $BASE/healthz >/dev/null 2>&1 && break; sleep 0.5; done; curl -fsS $BASE/healthz >/dev/null 2>&1 && pass "ao serve is up" || { fail "serve did not start"; tail -n 5 $RD/serve.log; }
# credentials of each class, values in the stand-in vault (version 1: the page shows Rotate): a shared tool token, a project login with two fields and a long name, a project secret file
for c in "credentials/forge-bot-token/value|agent_orchestrator/credentials/forge-bot-token|value|tool|forge-bot-token" \
         "projects/demo/browser-admin-login-for-a-long-named-test-site/username|projects/demo/browser-admin-login-for-a-long-named-test-site|username|tool|browser-admin-login-for-a-long-named-test-site" \
         "projects/demo/browser-admin-login-for-a-long-named-test-site/password|projects/demo/browser-admin-login-for-a-long-named-test-site|password|tool|browser-admin-login-for-a-long-named-test-site" \
         "projects/demo/site-deploy-key/value|projects/demo/site-deploy-key|value|file|site-deploy-key"; do
  IFS='|' read -r name path field kind label <<<"$c"
  printf '{"data":{"%s":"x-test"}}' "$field" | curl -fsS -X POST -H @<(printf 'X-Vault-Token: %s' stand-in-token) -d @- http://127.0.0.1:$VPORT/v1/${path%%/*}/data/${path#*/} >/dev/null || fail "vault write $name"
  psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "insert into ao.secret_refs(name,bao_path,bao_field,connector_only,kind,label) values ('$name','$path','$field',false,'$kind','$label')" >/dev/null || fail "secret ref $name"
done
# each project's memory binding (the Memory tab answers only for a project that has one; managed, as the install makes it), and a failed run whose reason is one long unbreakable line
psql -h $PGSOCK -U ao_ci -d $DB -qAt -v ON_ERROR_STOP=1 <<'SQL' >/dev/null && pass "fixture: credentials, memory bindings, a failed run with a long reason" || fail "fixture SQL"
insert into ao.secret_refs(name,bao_path,bao_field,connector_only,kind) select 'memory/ao-p-'||slug||'/admin','memory/ao-p-'||slug||'/admin','token',false,'managed' from ao.projects on conflict do nothing;
insert into ao.runs(run_key,kind,agent_id,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,project_id,card_id,node_id,stage_key,fail_tag,reason,started_at,ended_at)
select 'overflow-run-1','step',a.id,'failed','rw',av.id,(select e.current_version_id from ao.envs e where e.project_id=c.project_id),
 'sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef',(select min(id) from ao.harness_versions),(select min(id) from ao.providers),'a-model-name-that-is-rather-long/v2-preview','high',
 'ao-run-demo-overflow-run-1-container-with-a-long-name',c.project_id,c.id,'n6','build','AGENT',
 'the harness exited 1: /usr/local/bin/some-tool --with-a-very-long-flag=/a/long/path/that/never/breaks/because/it/has/no/spaces/at/all/and/keeps/going/on/and/on',now()-interval '5 minutes',now()
from ao.cards c join ao.projects p on p.id=c.project_id, ao.agents a join lateral (select id from ao.agent_versions where agent_id=a.id order by id desc limit 1) av on true
where p.slug='demo' and a.name='engineer' order by c.id limit 1;
-- an INFRA-blocked card whose finding named its page (0736): a long reason and a long fix label, on the board tile and on the card page
update ao.cards set state='blocked', blocked_tag='INFRA', state_detail='the box image localhost/ao-tools-build:1 is not built on this box: a-long-unbroken-reason-/srv/ao_app/images/tools/build/with/a/path/that/never/breaks/at/all/and/goes/on', blocked_fix='{"href":"/health#box-images","label":"Open Box images on Health"}' where id=(select max(c.id) from ao.cards c join ao.projects p on p.id=c.project_id where p.slug='demo' and c.state<>'blocked');
SQL
RUN=$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select id from ao.runs where run_key='overflow-run-1'")
export EXTRA=/runs/$RUN
for BR in ${BROWSERS:-chromium firefox webkit}; do
  export BROWSER=$BR
  PW_TIMEOUT=900 ci/pw/run.sh t_overflow.js 2>&1 | tee /srv/ao_ci/data/out-overflow-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-overflow-$BR.log && pass "$BR: t_overflow.js: no screen is wider than the window at 1440 and 390 px" || fail "$BR: t_overflow.js"
done
finish

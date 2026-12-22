#!/usr/bin/env bash
# FN-mcpcheck on the CI box (R3-1, the cause): a server's tool names exist BEFORE the first run. The owner saves a server in the Settings form; the app asks the broker (its admin socket) for ONE
# tools/list with the credential from the vault, the names are recorded, and the form lists them for classing at once (ci/pw/t_mcpcheck.js). The server is the CI stand-in MCP server of
# ci/harness-proof/P3-mcp-fake (ci/fake/testmcp.py, bearer "testtoken"), the vault a stand-in (ci/fake/vault.py), the broker and the app the real binaries. No run is started.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh; . ops/pins.txt
# FPORT is the stand-in Forgejo's: the port above the stand-in MCP server's (t_remove.js derives it from MCP_URL)
DB=ao_ci_mcpcheck; PORT=8448; VPORT=8220; MPORT=8322; FPORT=8323; RD=/srv/ao_ci/data/mcpcheck; export BASE=http://127.0.0.1:$PORT LOGIN=uitest
cleanup() { for f in serve broker vault mcp forgejo; do [ -f $RD/$f.pid ] && kill -TERM $(cat $RD/$f.pid) 2>/dev/null; done; ci_db_drop $DB; }
trap cleanup EXIT
export XDG_RUNTIME_DIR=/run/user/$(id -u)
go build -o bin/ ./cmd/... || { fail "build"; finish; exit; }
mkdir -p $RD/bao; find $RD -mindepth 1 -maxdepth 1 ! -name bao -delete; ci/stack need pg playwright >/dev/null 2>&1
expect_ok "fresh CI database" ci_db_new $DB
export AO_DSN="$(ci_dsn $DB)"
expect_ok "ao seed" bin/ao seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$PWD/harness/fake" --contract-ok
for f in broker-role-id broker-secret-id writer-role-id writer-secret-id; do echo stand-in > $RD/bao/$f; done
FAKE_VAULT_WRITABLE=1 setsid nohup python3 ci/fake/vault.py $VPORT >> $RD/vault.log 2>&1 < /dev/null & echo $! > $RD/vault.pid
setsid nohup python3 ci/fake/testmcp.py http $MPORT >> $RD/mcp.log 2>&1 < /dev/null & echo $! > $RD/mcp.pid
setsid nohup python3 ci/fake/fakeforgejo.py $FPORT >> $RD/forgejo.log 2>&1 < /dev/null & echo $! > $RD/forgejo.pid
sleep 1
# the project's own secrets: the stand-in server's bearer (good) and a wrong one (bad), both under projects/demo/ as a Secrets tab declares them
for kv in good:testtoken bad:nope; do
  printf '{"data":{"%s":"%s"}}' "${kv%%:*}" "${kv#*:}" | curl -fsS -X POST -H @<(printf 'X-Vault-Token: %s' stand-in-token) -d @- http://127.0.0.1:$VPORT/v1/projects/data/demo/mcpcheck-${kv%%:*} >/dev/null && pass "vault: the ${kv%%:*} token is held" || fail "vault write ${kv%%:*}"
done
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "insert into ao.secret_refs(name,bao_path,bao_field,connector_only) values ('projects/demo/mcpcheck/good','projects/demo/mcpcheck-good','good',false),('projects/demo/mcpcheck/bad','projects/demo/mcpcheck-bad','bad',false)" >/dev/null
mkdir -p $RD/cw   # the broker's connectors: the code host case of t_remove.js asks the forgejo module (the stand-in Forgejo answers)
env AO_DSN="$AO_DSN" AO_ADMIN_SOCK=$RD/admin.sock AO_BAO_ADDR=http://127.0.0.1:$VPORT AO_BAO_DIR=$RD/bao AO_CONNECTOR_DIR=$PWD/connectors AO_CONNECTOR_UID=$(id -u) AO_CONNECTOR_WORK=$RD/cw setsid nohup bin/ao-broker >> $RD/broker.log 2>&1 < /dev/null & echo $! > $RD/broker.pid
for i in $(seq 1 30); do [ -S $RD/admin.sock ] && break; sleep 0.5; done; [ -S $RD/admin.sock ] && pass "the broker is up" || fail "broker did not start"
export PASSWORD="$(openssl rand -base64 24)"; printf '%s\n' "$PASSWORD" | bin/ao admin set-password uitest --role owner >/dev/null 2>&1 && pass "owner-role test login created on stdin" || fail "set-password"
AO_LISTEN=127.0.0.1:$PORT AO_ADMIN_SOCK=$RD/admin.sock AO_RUNDIR=$RD/runs AO_ARTIFACTS=$RD/art setsid nohup bin/ao serve >> $RD/serve.log 2>&1 < /dev/null & echo $! > $RD/serve.pid
for i in $(seq 1 40); do curl -fsS $BASE/healthz >/dev/null 2>&1 && break; sleep 0.5; done; curl -fsS $BASE/healthz >/dev/null 2>&1 && pass "ao serve is up" || { fail "serve did not start"; tail -n 5 $RD/serve.log; }
export MCP_URL=http://127.0.0.1:$MPORT/mcp
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "$(asks_slot_sql demo probe)" >/dev/null   # the Environment page offers a tool-server slot for each name the workflow asks for: software asks for probe (target is answered by the project's targets)
for BR in ${BROWSERS:-chromium firefox webkit}; do
  export BROWSER=$BR
  ci/pw/run.sh t_mcpcheck.js 2>&1 | tee /srv/ao_ci/data/out-mcpcheck-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-mcpcheck-$BR.log && pass "$BR: t_mcpcheck.js" || fail "$BR: t_mcpcheck.js"
  [ "$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) from ao.runs")" = 0 ] && pass "$BR: no run was started: the names came from the save" || fail "$BR: a run exists"
  [ "$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select string_agg(t.name||'='||t.class, ',' order by t.name) from ao.mcp_tools t join ao.mcp_servers m on m.id=t.server_id where m.name='standin'")" = "ask=write,big=write,echo=read,png=write" ] && pass "$BR: the recorded names, echo classed read on the form" || fail "$BR: the classes in ao.mcp_tools"
  ci/pw/run.sh t_remove.js 2>&1 | tee /srv/ao_ci/data/out-remove-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-remove-$BR.log && pass "$BR: t_remove.js" || fail "$BR: t_remove.js"
  psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "$(slots_sql true "slots-'probe'")" >/dev/null
  psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "delete from ao.mcp_tools where server_id in (select id from ao.mcp_servers where name in ('standin','badstandin','spare'))" >/dev/null
  psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "delete from ao.mcp_servers where name in ('standin','badstandin','spare')" >/dev/null
done
finish

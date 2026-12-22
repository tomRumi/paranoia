#!/usr/bin/env bash
# FN-never on the CI box: the never list (setting egress_never_hosts) in a real browser (ci/pw/t_never.js): Settings shows it, an owner adds and removes a host by real clicks, a bad host is refused, and the
# project's Environment page shows it read-only with a link to Settings. The list is seeded from a never-hosts file, as a deploy does. Plain `ao serve` on its own database. BROWSERS=chromium for a quick run.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh; . ops/pins.txt
DB=ao_ci_never; PORT=8448; RD=/srv/ao_ci/data/never; export BASE=http://127.0.0.1:$PORT LOGIN=uitest
cleanup() { [ -f $RD/serve.pid ] && kill -TERM $(cat $RD/serve.pid) 2>/dev/null; ci_db_drop $DB; }
trap cleanup EXIT
export XDG_RUNTIME_DIR=/run/user/$(id -u)
go build -o bin/ ./cmd/... || { fail "build"; finish; exit; }
mkdir -p $RD; find $RD -mindepth 1 -delete; ci/stack need pg playwright >/dev/null 2>&1
expect_ok "fresh CI database" ci_db_new $DB
export AO_DSN="$(ci_dsn $DB)"
printf '# the real site\nnever-seed.test\n' > $RD/never-hosts
expect_ok "ao seed with a never-hosts file" bin/ao seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$PWD/harness/fake" --contract-ok --never-hosts-file $RD/never-hosts
export PASSWORD="$(openssl rand -base64 24)"; printf '%s\n' "$PASSWORD" | bin/ao admin set-password uitest --role owner >/dev/null 2>&1 && pass "owner-role test login created on stdin" || fail "set-password"
AO_LISTEN=127.0.0.1:$PORT AO_RUNDIR=$RD/runs AO_ARTIFACTS=$RD/art setsid nohup bin/ao serve >> $RD/serve.log 2>&1 < /dev/null & echo $! > $RD/serve.pid
for i in $(seq 1 40); do curl -fsS $BASE/healthz >/dev/null 2>&1 && break; sleep 0.5; done; curl -fsS $BASE/healthz >/dev/null 2>&1 && pass "ao serve is up" || { fail "serve did not start"; tail -n 5 $RD/serve.log; }
for BR in ${BROWSERS:-chromium firefox webkit}; do
  export BROWSER=$BR
  ci/pw/run.sh t_never.js 2>&1 | tee /srv/ao_ci/data/out-never-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-never-$BR.log && pass "$BR: t_never.js" || fail "$BR: t_never.js"
done
[ "$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select value::text from ao.settings where key='egress_never_hosts'")" = '["never-seed.test"]' ] && pass "the list ends as it began: the file's host, nothing else" || fail "the never list after the browsers"
finish

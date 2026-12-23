#!/usr/bin/env bash
# M2.5 checkpoint: the fake runs the stages. A card of the seeded `check` project goes through Refinement, Build and QA to Done (a graph without publish: publish lands in slice 6),
# every run in a walled container with the broker's socket, and the owner's gates clicked in a real browser (Playwright).
# It runs on the CI instance (127.0.0.1:8412, own database, AO_WALLS=1, its own broker process, the wall stack). This is what ci/run-all runs. There is no run of it on the owner's instance: it would create a project and agents there (ci/liveguard.sh).
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
DB=ao_ci_m25; PORT=8412; RD=/srv/ao_ci/data/m25; INST=ao-ci-m25; export BASE=http://127.0.0.1:$PORT LOGIN=uitest BROWSER=chromium
go build -o bin/ ./cmd/... || { fail "build"; finish; exit; }
cleanup() { [ -f $RD/serve.pid ] && kill -TERM $(cat $RD/serve.pid) 2>/dev/null; [ -f $RD/broker.pid ] && kill -TERM $(cat $RD/broker.pid) 2>/dev/null; sleep 2
  podman ps -aq --filter label=ao.instance=$INST | xargs -r podman rm -f -v -t0 >/dev/null 2>&1
  for n in $(podman network ls --filter label=ao.instance=$INST --format '{{.Name}}'); do podman network disconnect $n aoci-wall-squid >/dev/null 2>&1; podman network rm $n >/dev/null 2>&1; done; ci_db_drop $DB; }
trap cleanup EXIT
mkdir -p $RD; rm -rf $RD/*; ci/stack need pg images wall playwright >/dev/null 2>&1
expect_ok "fresh CI database" ci_db_new $DB
export AO_DSN="$(ci_dsn $DB)"
ref=$(podman image inspect localhost/aoci-env:1 --format '{{index .RepoDigests 0}}')
expect_ok "ao seed (the check project, the fake harness)" bin/ao seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$PWD/harness/fake" --contract-ok
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "update ao.env_versions set image_ref='${ref%@*}', image_digest='${ref#*@}'" >/dev/null   # an image with curl: the fake calls the broker in every run
export PASSWORD="$(openssl rand -base64 24)"; printf '%s\n' "$PASSWORD" | bin/ao admin set-password uitest --role owner >/dev/null 2>&1 && pass "owner-role test login created on stdin" || fail "set-password"
mkdir -p $RD/runs $RD/socks $RD/art
AO_DSN="$AO_DSN" AO_ADMIN_SOCK=$RD/admin.sock setsid nohup bin/ao-broker >> $RD/broker.log 2>&1 < /dev/null & echo $! > $RD/broker.pid
for i in $(seq 1 30); do [ -S $RD/admin.sock ] && break; sleep 0.5; done; [ -S $RD/admin.sock ] && pass "the broker is up (admin socket)" || fail "broker did not start"
AO_WALLS=1 AO_LISTEN=127.0.0.1:$PORT AO_RUNDIR=$RD/runs AO_ARTIFACTS=$RD/art AO_INSTANCE=$INST AO_NET_BASE=10.91 AO_NET_FIRST=201 AO_NET_LAST=240 AO_SQUID=aoci-wall-squid AO_LISTS=/srv/ao_ci/data/wall/lists \
  AO_SOCKET_ROOT=$RD/socks AO_ADMIN_SOCK=$RD/admin.sock setsid nohup bin/ao serve >> $RD/serve.log 2>&1 < /dev/null & echo $! > $RD/serve.pid
for i in $(seq 1 40); do curl -fsS $BASE/healthz >/dev/null 2>&1 && break; sleep 0.5; done; curl -fsS $BASE/healthz >/dev/null 2>&1 && pass "ao serve is up with AO_WALLS=1" || { fail "serve did not start"; tail -n 5 $RD/serve.log; }
ci/pw/run.sh t_m25.js 2>&1 | tee /srv/ao_ci/data/out-m25.log | sed 's/^/   /'
[ "${PIPESTATUS[0]}" = 0 ] && pass "Playwright t_m25.js: a card goes Refinement, Build, QA, Done with both owner gates clicked" || fail "t_m25.js"
ci/pw/run.sh t_decision.js 2>&1 | tee /srv/ao_ci/data/out-decision.log | sed 's/^/   /'
[ "${PIPESTATUS[0]}" = 0 ] && pass "Playwright t_decision.js: the pane at 1440 and 375 px, by keyboard, a formatted scope, own words in the Inbox" || fail "t_decision.js"
# the runs really were walled: three runs, each with a grant and a socket, on their own networks (the networks are gone now)
n=$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) from ao.runs where status='ok' and grant_json is not null and socket_dir is not null"); [ "$n" -ge 3 ] && pass "$n runs finished ok, each with a broker grant and a socket" || fail "runs with a grant: $n"
sleep 3; [ "$(podman ps -aq --filter label=ao.instance=$INST | wc -l)" = 0 ] && [ "$(podman network ls --filter label=ao.instance=$INST --format '{{.Name}}' | wc -l)" = 0 ] && pass "no container and no run network is left" || fail "left behind"
grep -iE "$(printf 'sk-an%s' t-)|hvs\\." $RD/serve.log $RD/broker.log >/dev/null && fail "key-shaped text in a log" || pass "no key-shaped text in the logs"
finish

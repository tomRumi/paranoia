#!/usr/bin/env bash
# PAR-136 A6, walled: three small cards in an order, in the check project's workflow without its two owner gates and with the deputy-owner's tick, go from scope to Done with no action of the
# owner after the order: every run in a walled container with the broker's socket and the fake harness. It runs on the CI instance (127.0.0.1:8439, own database, AO_WALLS=1).
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
DB=ao_ci_three; PORT=8439; RD=/srv/ao_ci/data/three; INST=ao-ci-three; export BASE=http://127.0.0.1:$PORT LOGIN=uitest BROWSER=chromium
go build -o bin/ ./cmd/... || { fail "build"; finish; exit; }
cleanup() { [ -f $RD/serve.pid ] && kill -TERM $(cat $RD/serve.pid) 2>/dev/null; [ -f $RD/broker.pid ] && kill -TERM $(cat $RD/broker.pid) 2>/dev/null; sleep 2
  podman ps -aq --filter label=ao.instance=$INST | xargs -r podman rm -f -v -t0 >/dev/null 2>&1
  for n in $(podman network ls --filter label=ao.instance=$INST --format '{{.Name}}'); do podman network disconnect $n aoci-wall-squid >/dev/null 2>&1; podman network rm $n >/dev/null 2>&1; done; ci_db_drop $DB; }
trap cleanup EXIT
mkdir -p $RD; rm -rf $RD/*; ci/stack need pg images wall playwright >/dev/null 2>&1
# a copy of the seed whose check workflow has no owner gate: the edges lead over each gate, its send-back edge goes with it
cp -a seed $RD/seed
python3 -I - $RD/seed/graphs/check.json <<'PY' || { fail "the workflow without gates"; finish; exit; }
import json, sys
g = json.load(open(sys.argv[1]))
gates = {n["id"] for n in g["nodes"] if n["type"] == "gate"}
after = {e["from"]: e["to"] for e in g["edges"] if e["from"] in gates and e["kind"] == "next"}
g["nodes"] = [n for n in g["nodes"] if n["id"] not in gates]
g["edges"] = [dict(e, to=after.get(e["to"], e["to"])) for e in g["edges"] if e["from"] not in gates]
json.dump(g, open(sys.argv[1], "w"), indent=1)
PY
expect_ok "fresh CI database" ci_db_new $DB
export AO_DSN="$(ci_dsn $DB)"
ref=$(podman image inspect localhost/aoci-env:1 --format '{{index .RepoDigests 0}}')
expect_ok "ao seed (the check project without owner gates, the fake harness)" bin/ao seed --seed-dir "$RD/seed" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$PWD/harness/fake" --contract-ok
q() { psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "$1"; }
q "update ao.env_versions set image_ref='${ref%@*}', image_digest='${ref#*@}'" >/dev/null
export PASSWORD="$(openssl rand -base64 24)"; printf '%s\n' "$PASSWORD" | bin/ao admin set-password uitest --role owner >/dev/null 2>&1 && pass "owner-role test login created on stdin" || fail "set-password"
mkdir -p $RD/runs $RD/socks $RD/art
AO_DSN="$AO_DSN" AO_ADMIN_SOCK=$RD/admin.sock setsid nohup bin/ao-broker >> $RD/broker.log 2>&1 < /dev/null & echo $! > $RD/broker.pid
for i in $(seq 1 30); do [ -S $RD/admin.sock ] && break; sleep 0.5; done; [ -S $RD/admin.sock ] && pass "the broker is up (admin socket)" || fail "broker did not start"
AO_WALLS=1 AO_LISTEN=127.0.0.1:$PORT AO_RUNDIR=$RD/runs AO_ARTIFACTS=$RD/art AO_INSTANCE=$INST AO_NET_BASE=10.91 AO_NET_FIRST=201 AO_NET_LAST=240 AO_SQUID=aoci-wall-squid AO_LISTS=/srv/ao_ci/data/wall/lists \
  AO_SOCKET_ROOT=$RD/socks AO_ADMIN_SOCK=$RD/admin.sock setsid nohup bin/ao serve >> $RD/serve.log 2>&1 < /dev/null & echo $! > $RD/serve.pid
for i in $(seq 1 40); do curl -fsS $BASE/healthz >/dev/null 2>&1 && break; sleep 0.5; done; curl -fsS $BASE/healthz >/dev/null 2>&1 && pass "ao serve is up with AO_WALLS=1" || { fail "serve did not start"; tail -n 5 $RD/serve.log; }
ci/pw/run.sh t_three.js 2>&1 | tee /srv/ao_ci/data/out-three.log | sed 's/^/   /'
[ "${PIPESTATUS[0]}" = 0 ] && pass "Playwright t_three.js: three cards in an order went to Done" || fail "t_three.js"
got=$(q "select count(*) from ao.cards where title like 'PAR-136 three %' and state='done'"); [ "$got" = 3 ] && pass "3 cards are Done" || fail "Done: $got of 3"
got=$(q "select count(*) from ao.history h join ao.cards c on c.id=h.card_id join ao.actors a on a.id=h.actor_id where c.title like 'PAR-136 three %' and h.action='card.moved' and h.after->>'stage'='refinement' and a.name='deputy-owner'")
[ "$got" = 3 ] && pass "each was started by the deputy-owner" || fail "started by the deputy-owner: $got of 3"
got=$(q "select count(*) from ao.history h join ao.cards c on c.id=h.card_id join ao.actors a on a.id=h.actor_id where c.title like 'PAR-136 three %' and a.kind='user' and h.action in ('card.moved','card.rerun')")
[ "$got" = 0 ] && pass "the owner moved and re-ran nothing" || fail "moves by a person: $got"
sleep 3; [ "$(podman ps -aq --filter label=ao.instance=$INST | wc -l)" = 0 ] && pass "no container is left" || fail "a container is left behind"
finish

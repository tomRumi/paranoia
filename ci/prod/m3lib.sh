# sourced by ci/features/runs/agent-given.sh, M3.3.sh and M3.4.sh: the instance of slice 3's product-path items (Pi or the CLI as a real harness, in the walled launcher, with the real broker) and the small HTTP helpers
# that drive it as the owner. Before sourcing: DB, PORT, RD, INST, NETFIRST, NETLAST. m3_boot makes a fresh database, installs the harness trees, adds the stand-in provider, starts the broker and
# the app and signs in; m3_cleanup (trap it) takes all of it away. Nothing here is a secret on an argv: the password travels on stdin.
# The stand-in model (aoci-wall-llm) has ONE scenario and ONE step counter, and `llm` resets them. A script that sources this file OWNS it for its whole run: it re-runs itself once under
# /srv/ao_ci/wallllm.lock (flock -o: the lock is held by flock alone, so no daemon the script starts inherits it). Else M5.6 and M6.2 (rest lane of ci/run-all) clobbered M3.2 and M3.4 (wall lane)
# and the other way round (slice-end #2: M5.6 "ended without a typed result"). Proved by ci/harness-proof/P0b-wallllm.sh (in M0.6).
# Root (ci/real/M56prod.sh on the deployed instance) uses none of it (the stand-in model is the CI user's container) and opens no file in the CI user's tree (LLD 3.2): it skips the lock.
if [ "${WALLLLM_LOCKED:-}" != 1 ] && [ "$(id -u)" != 0 ]; then
  [ "${BASH_SOURCE[1]:-}" = "$0" ] && [ -f "$0" ] || { echo "ci/prod/m3lib.sh must be sourced by a script file (it re-runs it under wallllm.lock); by hand set WALLLLM_LOCKED=1 after taking the lock" >&2; return 2 2>/dev/null || exit 2; }
  exec env WALLLLM_LOCKED=1 flock -o /srv/ao_ci/wallllm.lock "$0" "$@"
fi
. ci/lib.sh; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
export BASE LOGIN PASSWORD   # for ci/pw/run.sh (names only, never values on an argv)
BASE=${BASE:-http://127.0.0.1:$PORT}; LOGIN=${LOGIN:-uitest}; JAR=${JAR:-$RD/jar}
PIDIR_=/srv/ao_ci/data/harness/pi/$PI_VERSION; CCDIR_=/srv/ao_ci/data/harness/claude/$CC_VERSION
q() { if [ -n "${M34_PSQL:-}" ]; then live_sql_ok "$1" || return 1; sudo -u postgres psql -d agent_orchestrator -qAt -c "$1"; else psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "$1"; fi; }
llm() { podman exec aoci-wall-llm python3 -c "import urllib.request;urllib.request.urlopen('http://127.0.0.1:8080/_ctl?scenario=$1&mode=${2:-ok}&arg=${3:-}').read()"; }   # which script the stand-in model follows next
post() { local a u=; for a in "$@"; do case $a in http://*|https://*) u=$a;; esac; done; live_http_ok "$u" || { echo refused-live-write; return 1; }; curl -sS -b $JAR -c $JAR -H "Origin: $BASE" -o ${OUT:-/dev/null} -w '%{http_code}' "$@"; }   # a write: a live URL is let through only on a work route (ci/liveguard.sh)
get() { curl -sS -b $JAR "$BASE$1"; }
PROJECT=${PROJECT:-check}
cardid() { q "select c.id from ao.cards c where c.project_id=(select id from ao.projects where slug='$PROJECT') and c.no=${1##*-}"; }
state() { q "select state from ao.cards where id=$(cardid $1)"; }
detail() { q "select state_detail from ao.cards where id=$(cardid $1)"; }
until_s() { local key=$1 want=$2 t=${3:-90} i; for i in $(seq 1 $t); do [ "$(state $key)" = "$want" ] && return 0; sleep 1; done; return 1; }
newcard() { post -D $RD/nc.h -F "title=$1" -F "body=${2:-}" -F "scope=${3:-}" -F "criteria=${CRITERIA:-The work is done}" -F project=$PROJECT $BASE/cards >/dev/null; grep -io 'location:.*added=[A-Za-z]*-[0-9]*' $RD/nc.h | grep -o '[A-Za-z]*-[0-9]*$' | head -n 1; }   # the app answers a new card with a redirect to the board, naming it
place() { post -d "to=$2&cmd=m3-$1-$2-$RANDOM" $BASE/cards/$1/move; }
lastrun() { q "select $2 from ao.runs where card_id=$(cardid $1) order by id desc limit 1"; }
m3_cleanup() { [ -f $RD/vault.pid ] && kill -TERM $(cat $RD/vault.pid) 2>/dev/null; [ -f $RD/serve.pid ] && kill -TERM $(cat $RD/serve.pid) 2>/dev/null; [ -f $RD/broker.pid ] && kill -TERM $(cat $RD/broker.pid) 2>/dev/null; sleep 2
  podman ps -aq --filter label=ao.instance=$INST | xargs -r podman rm -f -v -t0 >/dev/null 2>&1
  for n in $(podman network ls --filter label=ao.instance=$INST --format '{{.Name}}'); do podman network disconnect $n aoci-wall-squid >/dev/null 2>&1; podman network rm $n >/dev/null 2>&1; done; ci_db_drop $DB; }
# m3_serve : the walled app, as deployed (AO_WALLS=1, the run networks, the shared proxy, the broker's admin socket). m3_boot starts it with this; a script that must restart the app (M1.3's SSE
# across a restart) calls it again, after m3_boot, with the same environment.
m3_serve() {
  env ${M3_MEMENV[@]+"${M3_MEMENV[@]}"} AO_WALLS=1 AO_LISTEN=127.0.0.1:$PORT AO_RUNDIR=$RD/runs AO_ARTIFACTS=$RD/art AO_INSTANCE=$INST AO_NET_BASE=10.91 AO_NET_FIRST=$NETFIRST AO_NET_LAST=$NETLAST AO_SQUID=aoci-wall-squid AO_LISTS=/srv/ao_ci/data/wall/lists \
    AO_SOCKET_ROOT=$RD/socks AO_ADMIN_SOCK=$M3_SOCK setsid nohup bin/ao serve >> $RD/serve.log 2>&1 < /dev/null & echo $! > $RD/serve.pid
}
# M3_OWNER=all: the whole owner config is imported (ci/lib.sh owner_import), not only its providers and targets.
# M3_SEED_DIR: a seed folder other than seed/ (a CI-only workflow beside it); M3_BROKER_ENV: more environment for the broker, words of NAME=value (the connector directory, M6.2).
# m3_boot [claude] : the CI instance. With "claude" the CLI tree is installed too. With M3_MEMORY=1 the instance has memory as the product has it (slice 4): the CI hms (ci/stack need hms),
# a stand-in vault that keeps the tokens the broker mints, the broker with AO_MEMORY_URL and the token directory, and `ao memory seed` done: a run gets project_memory, agent_memory and shared_memory through the gateway.
m3_boot() {
  mkdir -p $RD; find $RD -mindepth 1 -delete; ci/stack need pg images wall >/dev/null 2>&1
  go build -o bin/ ./cmd/... || { fail "build"; finish; exit; }
  [ -x $PIDIR_/run ] || ci/harness-proof/stage.sh >/dev/null 2>&1
  expect_ok "fresh CI database" ci_db_new $DB
  export AO_DSN="$(ci_dsn $DB)"
  [ -n "$OWNER_CFG" ] && expect_ok "the owner's config (${M3_OWNER:-providers, targets, secret names}) from the owner's export (import, before the seed)" owner_import "${M3_SEED_DIR:-$PWD/seed}" ${M3_OWNER:-}
  expect_ok "ao seed (the fake harness, the tool environments, the check project)" bin/ao seed --seed-dir "${M3_SEED_DIR:-$PWD/seed}" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$PWD/harness/fake" --contract-ok
  expect_ok "ao harness install: Pi, with its manifest and tree hash" bin/ao harness install $PIDIR_ --contract-ok --current
  [ "${1:-}" = claude ] && expect_ok "ao harness install: the Claude CLI" bin/ao harness install $CCDIR_ --contract-ok --current
  local ref; ref=$(podman image inspect localhost/aoci-env:1 --format '{{index .RepoDigests 0}}')
  q "insert into ao.providers(name,wire,base_url,auth) values ('fake-llm','openai','http://llm.wall.test:8080/v1','none')" >/dev/null
  q "insert into ao.provider_models(provider_id,model,context_tokens) select id,'fake-model',128000 from ao.providers where name='fake-llm'" >/dev/null
  local eg=${M3_EGRESS_JSON:-'[{"host":"llm.wall.test","allowed_in":"both"}]'}
  q "update ao.env_versions set image_ref='${ref%@*}', image_digest='${ref#*@}', egress='$eg'" >/dev/null   # the step environment becomes one with bash, jq and the model provider on its list
  PASSWORD="$(openssl rand -hex 20)"; printf '%s\n' "$PASSWORD" | bin/ao admin set-password uitest --role owner >/dev/null 2>&1 && pass "owner-role test login created on stdin" || fail "set-password"
  mkdir -p $RD/runs $RD/socks $RD/art
  if [ -n "${M3_BROKER_HAND:-}" ]; then   # the broker is another user (ao_broker): it opens each run's socket in $RD/socks, as in production (ops/install.sh:28-29: x on the parent, rwx plus a default entry on the socket root)
    setfacl -m u:ao_broker:--x $RD; setfacl -m u:ao_broker:rwx $RD/socks; setfacl -d -m u:ao_broker:rwx $RD/socks
  fi
  M3_MEMENV=()
  if [ -n "${M3_MEMORY:-}" ]; then
    [ -x /srv/ao_ci/hms/bin/hms ] || { fail "no CI hms at /srv/ao_ci/hms/bin/hms: ops/hms-sync.sh, then ci/box/run.sh memory-ci"; finish; exit; }
    expect_ok "the CI hms answers on 18766 (its own home and token directory)" ci/stack need hms
    M3_MEMENV=(AO_MEMORY_URL=http://127.0.0.1:18766 AO_MEMORY_TOKENS_DIR=/srv/ao_ci/hms/tokens AO_BAO_MOUNT=agent_orchestrator)
  fi
  if [ -n "${FAKE_VAULT_OR:-}${FAKE_VAULT_CC:-}${M3_MEMORY:-}" ]; then   # the real-model halves: provider keys the root half read (read only) from the real vault reach the broker through a stand-in vault, by environment only
    local vp=${VPORT:-8219}; mkdir -p $RD/bao; for f in broker-role-id broker-secret-id writer-role-id writer-secret-id; do echo stand-in > $RD/bao/$f; done
    FAKE_VAULT_WRITABLE=${M3_MEMORY:+1} setsid nohup python3 ci/fake/vault.py $vp >> $RD/vault.log 2>&1 < /dev/null & echo $! > $RD/vault.pid
    unset FAKE_VAULT_OR FAKE_VAULT_CC; export AO_BAO_ADDR=http://127.0.0.1:$vp AO_BAO_DIR=$RD/bao; sleep 1
  fi
  M3_SOCK=$RD/admin.sock
  if [ -n "${M3_BROKER_HAND:-}" ]; then   # M6.3: the broker is the root half's (ao_broker, with the real vault): say the database is ready, wait for it, use its socket M3_ADMIN_SOCK
    M3_SOCK=$M3_ADMIN_SOCK; touch $M3_BROKER_HAND/db-ready
    for i in $(seq 1 120); do [ -f $M3_BROKER_HAND/broker-ready ] && break; sleep 0.5; done; [ -S $M3_SOCK ] && pass "the broker (ao_broker, started by the root half) answers on its admin socket" || fail "the root half's broker is not there"
  else
    env AO_DSN="$AO_DSN" AO_ADMIN_SOCK=$RD/admin.sock ${M3_BROKER_ENV:-} ${M3_MEMENV[@]+"${M3_MEMENV[@]}"} setsid nohup bin/ao-broker >> $RD/broker.log 2>&1 < /dev/null & echo $! > $RD/broker.pid
    for i in $(seq 1 30); do [ -S $RD/admin.sock ] && break; sleep 0.5; done; [ -S $RD/admin.sock ] && pass "the broker is up" || fail "broker did not start"
  fi
  [ -n "${M3_MEMORY:-}" ] && { expect_ok "ao memory seed (namespaces, tokens in the vault, active notes)" env AO_ADMIN_SOCK=$RD/admin.sock ${M3_MEMENV[@]+"${M3_MEMENV[@]}"} bin/ao memory seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects"; }
  m3_serve
  for i in $(seq 1 40); do curl -fsS $BASE/healthz >/dev/null 2>&1 && break; sleep 0.5; done; curl -fsS $BASE/healthz >/dev/null 2>&1 && pass "ao serve is up with AO_WALLS=1" || { fail "serve did not start"; tail -n 5 $RD/serve.log; }
  [ "$(printf 'login=uitest&password=%s' "$PASSWORD" | post -d @- $BASE/login)" = 303 ] && pass "signed in as the owner" || fail "login"
}

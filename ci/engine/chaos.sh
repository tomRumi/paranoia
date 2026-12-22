#!/usr/bin/env bash
# ci/engine/chaos.sh DURATION [--floor N] [--plant NAME] [--scale F] [--cards N] [--engines N] [--detach] [--tag T]
#
# EG4, the chaos soak (design 4.10, backlog "Engine gate" 4; faults in ci/engine/FAULTS.md). The real engine (three processes), the real podman launcher, the fake harness and
# connector and the real web handlers, on a database of its own in a Postgres of its own, under a load that clicks like the owner, with the faults of the catalogue, and an
# external checker that reads only the database, podman and HTTP.
#
#   ci/engine/chaos.sh 4h --floor 20 --detach     the full form: survives the SSH session (systemd-run --user), prints where its log is
#   ci/engine/chaos.sh 3m --scale 30              a short smoke: the faults come about every 10 s
#   ci/engine/chaos.sh 90s --plant stall          a planted defect: the soak must FAIL (exit 1) and say what it found (see ci/engine/chaos-plants.sh)
#
# It runs from a frozen copy of the tree under /srv/ao_ci/soak/<revision>/ with its own binaries, database, data directory and ports, never from /srv/ao_ci/src (another worker
# syncs into src at any time), and it does not take ci.lock: a long run must not hold the suites hostage. Memory and CPU are bounded (systemd-run limits; containers 128 MB
# each, at most 12 at once); logs rotate at 16 MB; the free disk is watched (the run stops with a message below 25 GB).
set -uo pipefail
DUR=${1:?usage: chaos.sh DURATION [--floor N] [--plant NAME] [--detach]}; shift
NOFAULTS=0; FLOOR=0; PLANT=""; SCALE=1; CARDS=55; ENGINES=3; DETACH=0; TAG=""; PORT=""
while [ $# -gt 0 ]; do case $1 in
  --floor) FLOOR=$2; shift 2;; --plant) PLANT=$2; shift 2;; --scale) SCALE=$2; shift 2;; --cards) CARDS=$2; shift 2;; --engines) ENGINES=$2; shift 2;;
  --detach) DETACH=1; shift;; --nofaults) NOFAULTS=1; shift;; --tag) TAG=$2; shift 2;; --port) PORT=$2; shift 2;; *) echo "chaos.sh: unknown $1"; exit 2;; esac; done
cd "$(dirname "$0")/../.."; . ci/lib.sh
export XDG_RUNTIME_DIR=/run/user/$(id -u)
rev=$(cut -c1-12 REVISION 2>/dev/null || echo none)
[ -n "$TAG" ] || TAG="${rev}${PLANT:+-plant-$PLANT}-$(date +%m%d%H%M)"
ROOT=/srv/ao_ci/soak/$TAG
OUT=/srv/ao_ci/data/chaos/$TAG

if [ "${CHAOS_FROZEN:-}" != 1 ]; then
  ci/engine/leftovers.sh "$TAG" || exit $?   # refuse over a live soak of this tag; clear the engines an earlier one left (they share this tag's ports and lock)
  # 1. freeze: a copy of the tree, built there
  free=$(df --output=avail -BG /srv | tail -1 | tr -dc 0-9); [ "$free" -ge 25 ] || { echo "chaos.sh: only ${free} GB free, the soak needs more than 25"; exit 3; }
  ci_rm "$ROOT"; mkdir -p "$ROOT/src" "$OUT"
  tar --exclude=.git --exclude=./bin -cf - . | tar -xf - -C "$ROOT/src"
  cd "$ROOT/src"
  tags=""; [ -z "$PLANT" ] || tags="-tags breakfixture"
  mkdir -p bin
  go build $tags -ldflags "-X main.revision=$rev" -o bin/ ./cmd/... && go build $tags -o bin/engd ./ci/engine/engd && go build -o bin/chaos ./ci/engine/chaos || { echo "chaos.sh: build failed"; exit 1; }
  args=("$DUR" --floor "$FLOOR" --scale "$SCALE" --cards "$CARDS" --engines "$ENGINES" --tag "$TAG"); [ -z "$PLANT" ] || args+=(--plant "$PLANT"); [ $NOFAULTS = 0 ] || args+=(--nofaults); [ -z "$PORT" ] || args+=(--port "$PORT")
  if [ $DETACH = 1 ]; then
    if systemd-run --user --collect --unit="ao-soak-$TAG" -p MemoryMax=4G -p CPUQuota=300% -E CHAOS_FROZEN=1 -E PATH="$PATH" -E GOFLAGS="$GOFLAGS" -E XDG_RUNTIME_DIR="$XDG_RUNTIME_DIR" -E SOAK_BUDGET_MB="${SOAK_BUDGET_MB:-}" \
         "$ROOT/src/ci/engine/chaos.sh" "${args[@]}" >/dev/null 2>"$OUT/systemd-run.err"; then
      echo "soak $TAG started under systemd (unit ao-soak-$TAG); log $OUT/chaos.log, report $OUT/report.txt when it ends; stop it with: systemctl --user stop ao-soak-$TAG"; exit 0
    fi
    echo "systemd-run failed ($(cat "$OUT/systemd-run.err")); starting with setsid"
    CHAOS_FROZEN=1 setsid nohup "$ROOT/src/ci/engine/chaos.sh" "${args[@]}" >"$OUT/stdout.log" 2>&1 < /dev/null &
    echo "soak $TAG started (pid $!); log $OUT/chaos.log"; exit 0
  fi
  CHAOS_FROZEN=1 exec "$ROOT/src/ci/engine/chaos.sh" "${args[@]}"
fi

# ---- from here on: running inside the frozen copy ($ROOT/src) --------------------------------------------------------
mkdir -p "$ROOT/pg/data" "$ROOT/pgsock" "$ROOT/run/ctl" "$OUT"; chmod 777 "$ROOT/run" "$ROOT/run/ctl"; chmod 700 "$ROOT/pg/data" "$ROOT/pgsock"
INST="soak-$(echo "$TAG" | tr -c 'a-z0-9\n' '-' | cut -c1-40)"
PGC="aosoak-pg-$(echo "$TAG" | tr -c 'a-z0-9\n' '-' | cut -c1-40)"
[ -n "$PORT" ] || PORT=$((18300 + $(echo "$TAG" | cksum | cut -d' ' -f1) % 400 * 4))
. ops/pins.txt
cleanup() {
  [ -n "${WATCH:-}" ] && kill "$WATCH" 2>/dev/null
  podman ps -aq --filter label=ao.instance="$INST" | xargs -r podman rm -f -v -t0 >/dev/null 2>&1
  podman rm -f -v -t2 "$PGC" >/dev/null 2>&1
  cp -r "$ROOT/run/connector" "$OUT/" 2>/dev/null; ci_rm "$ROOT/pg" "$ROOT/run"
}
trap cleanup EXIT
echo "soak $TAG: instance $INST, postgres $PGC, web ports $PORT.., out $OUT"
podman run -d --name "$PGC" --label ao.soak="$INST" --userns keep-id:uid=$(id -u),gid=$(id -g) --user $(id -u):$(id -g) --network none --memory 1g --pids-limit 300 \
  -e POSTGRES_USER=ao_ci -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_INITDB_ARGS="--auth-local=trust" -e PGDATA=/pgdata \
  -v "$ROOT/pg/data":/pgdata:rw -v "$ROOT/pgsock":/var/run/postgresql:rw "$IMG_PG" \
  postgres -c listen_addresses= -c unix_socket_directories=/var/run/postgresql -c max_connections=100 -c max_wal_size=512MB >/dev/null || { echo "postgres did not start"; exit 1; }
# the image's first start runs a temporary server and then the real one: wait for the second "ready"
for i in $(seq 1 120); do [ "$(podman logs "$PGC" 2>&1 | grep -c 'ready to accept connections')" -ge 2 ] && psql -h "$ROOT/pgsock" -U ao_ci -d postgres -qAt -c 'select 1' >/dev/null 2>&1 && break; sleep 1; done
SOCK="$ROOT/pgsock"
psql -h "$SOCK" -U ao_ci -d postgres -qAt -v ON_ERROR_STOP=1 >/dev/null <<SQL || { echo "database setup failed"; exit 1; }
DO \$\$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='ao_owner') THEN CREATE ROLE ao_owner NOLOGIN; END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='ao_app') THEN CREATE ROLE ao_app LOGIN; END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='ao_broker') THEN CREATE ROLE ao_broker LOGIN; END IF;
END \$\$;
CREATE DATABASE chaos;
GRANT CREATE ON DATABASE chaos TO ao_owner;
SQL
export AO_DSN="host=$SOCK user=ao_ci dbname=chaos"
bin/ao migrate >/dev/null || { echo "migrate failed"; exit 1; }
ci/stack need images >/dev/null 2>&1 || true
SEED=$PWD/seed HARNESS_DIR=$PWD/harness/fake bin/engd chaossetup || exit 1
export CHAOS_PW="$(head -c 24 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 24)Aa1"
printf '%s\n' "$CHAOS_PW" | bin/ao admin set-password chaos-owner >/dev/null || { echo "owner user failed"; exit 1; }
# the free-disk watch: below 25 GB the soak stops with a message (the run ends; the report says why)
# and a budget of its own: what the soak itself holds on disk (its copy, database, run directories, logs) may not pass SOAK_BUDGET_MB (default 3072), whatever else the box is doing
( while sleep 60; do f=$(df --output=avail -BG /srv | tail -1 | tr -dc 0-9); if [ "$f" -lt 25 ]; then echo "DISK BELOW 25 GB ($f): stopping the soak" >> "$OUT/chaos.log"; pkill -TERM -f "bin/chaos -dir $OUT" ; break; fi
  used=$(du -sm "$ROOT" "$OUT" 2>/dev/null | awk '{s+=$1} END{print s+0}'); if [ "$used" -gt "${SOAK_BUDGET_MB:-3072}" ]; then echo "SOAK BUDGET PASSED: ${used} MB on disk (limit ${SOAK_BUDGET_MB:-3072}): stopping the soak" >> "$OUT/chaos.log"; pkill -TERM -f "bin/chaos -dir $OUT" ; break; fi; done ) &
WATCH=$!
secs=$DUR
case $DUR in *h) secs=$(( ${DUR%h} * 3600 ));; *m) secs=$(( ${DUR%m} * 60 ));; *s) secs=${DUR%s};; esac
bin/chaos -dir "$OUT" -rundir "$ROOT/run" -inst "$INST" -dsn "$AO_DSN" -pg "$PGC" -bin "$PWD/bin" -dur "${secs}s" -floor "$FLOOR" -scale "$SCALE" -cards "$CARDS" -engines "$ENGINES" $([ $NOFAULTS = 0 ] || echo -nofaults) -port "$PORT" -plant "$PLANT" -seed "$(date +%s)"
rc=$?
echo "chaos exit $rc" >> "$OUT/chaos.log"
exit $rc

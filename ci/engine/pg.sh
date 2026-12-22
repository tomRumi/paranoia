#!/usr/bin/env bash
# ci/engine/pg.sh up|down NAME : a Postgres of its own for a long run (the 100,000-step walk, the mutation run, the flake runs), on DISK under /srv/ao_ci/pg-<NAME>/, not on the
# shared CI Postgres, which every other worker uses and a long run (many databases, hours) would load and could fill. Prints the DSN for AO_TEST_DSN on "up".
# Its container (conmon) outlives the run that started it: in a scope of its own, not in the cgroup of the ao-ci*.service that called it (same reason as ci/services.sh; ci/harness-proof/P0c proves it).
[ -n "${CI_STACK_SCOPED:-}" ] || { export XDG_RUNTIME_DIR=/run/user/$(id -u); exec env CI_STACK_SCOPED=1 systemd-run --user --scope --quiet --collect "$0" "$@"; }
set -euo pipefail; cd "$(dirname "$0")/../.."; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
cmd=${1:?}; n=${2:?}; D=/srv/ao_ci/pg-$n; C=aoeg-pg-$n
case $cmd in
  up)
    podman container exists "$C" && podman start "$C" >/dev/null 2>&1 || {
      rm -rf "$D"; mkdir -p "$D/data" "$D/sock"; chmod 700 "$D/data" "$D/sock"
      podman run -d --name "$C" --label ao.pg="$n" --userns keep-id:uid=$(id -u),gid=$(id -g) --user $(id -u):$(id -g) --network none --memory 1g --pids-limit 300 \
        -e POSTGRES_USER=ao_ci -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_INITDB_ARGS="--auth-local=trust" -e PGDATA=/pgdata -v "$D/data":/pgdata:rw -v "$D/sock":/var/run/postgresql:rw "$IMG_PG" \
        postgres -c listen_addresses= -c unix_socket_directories=/var/run/postgresql -c fsync=off -c max_connections=200 >/dev/null; }
    for i in $(seq 1 90); do psql -h "$D/sock" -U ao_ci -d postgres -qAt -c 'select 1' >/dev/null 2>&1 && { echo "host=$D/sock user=ao_ci dbname=postgres"; exit 0; }; sleep 1; done
    echo "pg did not come up" >&2; exit 1;;
  down) podman rm -f -v -t2 "$C" >/dev/null 2>&1 || true; rm -rf "$D";;
esac

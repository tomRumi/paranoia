#!/usr/bin/env bash
# ci/offbox/test.sh [go test args] : the product's own Go suite OFF the box (design v3 §1.4, M1): any machine with rootless podman (a laptop, a CI runner) runs it, with nothing of the CI box
# (/srv/ao_ci, the ao_ci user, the box Postgres, OpenBao, the CI lock). A throwaway Postgres (IMG_PG) and a Go container (IMG_GOLANG, Go = GO_VERSION) both with --network none:
# the suite runs offline from vendor/, on a copy of the tree (tracked and untracked, not ignored files: a stray untracked file goes into the container too), and the database meets it on a Unix socket. a missing
# database fails a test, never skips it, and so does any other skip: the tests that need the box are listed by name with the reason in ci/offbox/box-tests.txt (held by
# ci/gates/offbox-box-tests.sh) and ci/offbox/summary.py turns a skip that is not listed into a failure. Default args: -count=1 -timeout 40m ./...; the run's `go test -json` is kept in
# ~/.cache/ao-offbox/last-run.json. Needs: podman (rootless), git, python3, about 2 GB of disk for the two images and the Go cache. OFFBOX_KEEP_CACHE=0 also deletes the Go
# build cache (~/.cache/ao-offbox/gocache) at the end.
set -euo pipefail; cd "$(dirname "$0")/../.."; . ops/pins.txt
[ $# -gt 0 ] && : "${OFFBOX_MIN_TESTS:=1}"   # a narrowed run (own args) asks only that something ran; the full run keeps summary.py's floor
[ $# -gt 0 ] || set -- -count=1 -timeout 40m ./...   # -count=1: a result cached from an earlier run is not a run
base=${XDG_CACHE_HOME:-$HOME/.cache}/ao-offbox; run=$base/run-$$; id=aooff-$$
mkdir -p "$base/gocache" "$run/pgdata" "$run/sock"; chmod 700 "$run/pgdata" "$run/sock"
cleanup() { podman rm -f -v -t2 "$id-pg" "$id-go" >/dev/null 2>&1 || true; rm -rf "$run"; [ "${OFFBOX_KEEP_CACHE:-1}" = 1 ] || rm -rf "$base/gocache"; }
trap cleanup EXIT
t0=$(date +%s)
# both containers run as the caller (keep-id), so the socket, the data and the cache are the caller's files and the tests do not run as root (a root test passes a permission check it should not)
me=(--userns keep-id --user "$(id -u):$(id -g)")
# the Go container: IMG_GOLANG plus jq (ci/offbox/Containerfile), built once per version of the two; the build is the only step with a network
img=localhost/ao-offbox-go:$(cat ci/offbox/Containerfile <(echo "$IMG_GOLANG") | sha256sum | cut -c1-12)
podman image exists "$img" || podman build -q --memory 1g --build-arg IMG_GOLANG="$IMG_GOLANG" -t "$img" -f ci/offbox/Containerfile ci/offbox >/dev/null
podman run -d --name "$id-pg" "${me[@]}" --network none --memory 1g --cpus 2 --pids-limit 400 \
  -e POSTGRES_USER=postgres -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_INITDB_ARGS=--auth-local=trust -e PGDATA=/pgdata \
  -v "$run/pgdata":/pgdata:rw -v "$run/sock":/var/run/postgresql:rw "$IMG_PG" \
  postgres -c listen_addresses= -c unix_socket_directories=/var/run/postgresql -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c max_connections=300 >/dev/null
# the image's entrypoint answers on the socket during its init (a temporary server) too: ready = init done AND the real server answers
for i in $(seq 1 120); do
  grep -q 'PostgreSQL init process complete' < <(podman logs "$id-pg" 2>&1) && podman exec "$id-pg" pg_isready -q -h /var/run/postgresql -U postgres && break
  [ "$i" = 120 ] && { echo "offbox: Postgres did not come up"; podman logs "$id-pg" | tail -20; exit 1; }; sleep 1
done
echo "offbox: Postgres up in $(( $(date +%s) - t0 ))s; go test $*"
t1=$(date +%s); rc=0; log=$base/last-run.json
git ls-files -z --cached --others --exclude-standard | tar --null --ignore-failed-read -T - -cf - 2>/dev/null |
  podman run -i --rm --init --name "$id-go" "${me[@]}" --network none --memory 3g --cpus 2 --pids-limit 4096 \
    -v "$run/sock":/var/run/postgresql:rw -v "$base/gocache":/gocache:rw \
    -e HOME=/tmp/home -e GOCACHE=/gocache -e GOPATH=/tmp/gopath -e GOFLAGS=-mod=vendor -e GOPROXY=off -e GOTOOLCHAIN=local -e CGO_ENABLED=0 \
    -e AO_TEST_DSN="host=/var/run/postgresql user=postgres dbname=postgres" \
    "$img" bash -c 'set -e; mkdir -p /tmp/home /tmp/src; tar -xf - -C /tmp/src; cd /tmp/src; go version >&2; exec go test -json "$@"' offbox "$@" >"$log" || rc=$?
echo "offbox: go test exit $rc in $(( $(date +%s) - t1 ))s (total $(( $(date +%s) - t0 ))s); the run: $log"
OFFBOX_MIN_TESTS="${OFFBOX_MIN_TESTS:-}" python3 -I ci/offbox/summary.py ci/offbox/box-tests.txt <"$log" || rc=1
exit $rc

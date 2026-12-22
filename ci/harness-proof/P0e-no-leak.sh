#!/usr/bin/env bash
# M0.6 proof 0e: a run leaves no resource behind (slice-end 2026-11-11: 1992 anonymous podman volumes, podman out of locks, M1.3 red). The comparison itself is shown to bite (ci/leak.sh, the run-level count).
# The removal is proved on a stack instance of its OWN, a `probe-p0e` part (ci/services.sh: the owner's own functions, its own container and anonymous volume, no network), recreated twice by a changed
# input and taken down; and on a Postgres of one's own (ci/engine/pg.sh) made and removed twice. It never touches the shared stack, which other lanes of a run-all use while this runs, and it follows the
# volumes of ITS containers by name (a count of all the user's volumes would move with whatever the other lanes do at that moment).
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
export XDG_RUNTIME_DIR=/run/user/$(id -u)
echo "== 1. the comparison bites"
out=$(ci/leak.sh compare "volumes=3 containers=5 networks=2" "volumes=9 containers=5 networks=2"); rc=$?
{ [ $rc = 1 ] && echo "$out" | grep -q 'LEAK: volumes grew from 3 to 9'; } && pass "six more volumes: red, in words ($out)" || fail "a grown volume count was not refused (rc $rc): $out"
out=$(ci/leak.sh compare "volumes=3 containers=5 networks=2" "volumes=3 containers=5 networks=4"); rc=$?
{ [ $rc = 1 ] && echo "$out" | grep -q 'networks grew'; } && pass "two more networks: red, in words" || fail "a grown network count was not refused: $out"
ci/leak.sh compare "volumes=3 containers=5 networks=2" "volumes=3 containers=4 networks=2" >/dev/null && pass "fewer containers is not a leak" || fail "a shrunk count was refused"

echo "== 2. a stack instance of one's own and a Postgres of one's own: recreated twice, then removed; their anonymous volumes go with them"
P=probe-p0e; C=aoci-probe-p0e
vols() { podman inspect -f '{{range .Mounts}}{{if .Name}}{{.Name}} {{end}}{{end}}' "$@" 2>/dev/null; }   # the named (here: anonymous) volumes of containers
left() { local v n=0; for v in "$@"; do podman volume exists "$v" && { n=$((n+1)); echo "   volume $v is still there" >&2; }; done; echo $n; }
T=$(mktemp -d); mkdir -p $T/ci; cp -r ci/fake $T/ci/fake; trap 'ci/stack down '$P' >/dev/null 2>&1; ci/engine/pg.sh down leaktest >/dev/null 2>&1; rm -rf $T' EXIT
ci/stack up $P >/dev/null 2>&1 || fail "the probe did not come up first"
v0=$(vols $C); [ -n "$v0" ] && pass "the probe has an anonymous volume of its own to lose ($v0)" || fail "the probe has no anonymous volume: the proof cannot see a leak"
ci/engine/pg.sh up leaktest >/dev/null 2>&1; ci/engine/pg.sh down leaktest   # once through, so everything that is made once exists
gone=""
for i in 1 2; do
  old=$(vols $C); echo "# cycle $i" >> $T/ci/fake/fake_provider.py
  STACK_SRC=$T ci/stack up $P >/dev/null 2>&1 || fail "cycle $i: the probe did not come up on the changed input"
  new=$(vols $C); [ -n "$new" ] && [ "$old" != "$new" ] || fail "cycle $i: the changed input did not recreate the probe (volumes $old -> $new)"
  gone="$gone $old"
  ci/engine/pg.sh up leaktest >/dev/null 2>&1 || fail "cycle $i: the own Postgres did not come up"
  pv=$(vols aoeg-pg-leaktest); ci/engine/pg.sh down leaktest; gone="$gone $pv"
done
gone="$gone $(vols $C)"; ci/stack down $P >/dev/null 2>&1
n=$(left $gone); c=$(podman ps -a --filter name=$C --format '{{.Names}}' | wc -l)
{ [ "$n" = 0 ] && [ "$c" = 0 ] && [ -n "${gone// }" ]; } && pass "two recreates and a down of the probe, two ups and downs of a Postgres: $(echo $gone | wc -w) anonymous volumes followed, none left, no container left" || fail "left behind: $n volume(s) of $(echo $gone | wc -w), $c container(s) (an rm without -v)"
finish

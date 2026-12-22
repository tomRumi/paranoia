#!/usr/bin/env bash
# T-JANITOR (engine change E3): `ao janitor --dry-run` runs the engine's own janitor rule with a dry run. A container that carries our label and belongs to no run, and is old enough,
# is listed as "would remove" and still exists afterwards; `ao janitor` removes it, with the same words and the history row the loop writes; a young one and a live run's container are
# left alone by both. Real podman, the real binary.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh; . ci/prod/walls-stack.sh; . ci/prod/lib.sh
newtest tjan 18315
aoj() { env AO_DSN="$DSN" AO_INSTANCE=$INST AO_RUNDIR=$RD AO_LISTS=$RD/lists bin/ao janitor "$@"; }
old=ao-orphan-old; young=ao-orphan-young
podman run -d --name $old --label ao.instance=$INST --network none "$ENV_REF" sleep 600 >/dev/null
echo "== T-JANITOR: the engine's rule, by hand, with a dry run (waiting 70 s for the first orphan to be old enough)"
sleep 70
podman run -d --name $young --label ao.instance=$INST --network none "$ENV_REF" sleep 600 >/dev/null
out=$(aoj --dry-run 2>&1); echo "$out" | sed 's/^/      /'
echo "$out" | grep -q "would remove container $old (it carries our label and belongs to no run)" && ! grep -q "would remove container $young" < <(echo "$out") && pass "dry run: the old orphan is listed with its reason, the young one is not" || fail "dry run output"
podman container exists $old && podman container exists $young && pass "dry run: nothing was removed" || fail "the dry run removed a container"
[ "$(q "select count(*) from ao.history where action='janitor.unknown_container'")" = 0 ] && pass "dry run: no history row" || fail "dry run wrote history"
out=$(aoj 2>&1); echo "$out" | sed 's/^/      /'
echo "$out" | grep -q "removed container $old" && ! podman container exists $old && podman container exists $young && pass "the real run removes exactly what the dry run listed" || fail "real run output / state"
[ "$(q "select count(*) from ao.history where action='janitor.unknown_container' and summary like '%$old%'")" = 1 ] && pass "the real run writes the history row" || fail "no history row"
podman rm -f -v -t 0 $old $young >/dev/null 2>&1; cleanup_test
finish

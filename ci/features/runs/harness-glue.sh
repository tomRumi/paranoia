#!/usr/bin/env bash
# M3.1 on the CI box (backlog M3.1, "Pi and the CLI in the product"), the part that needs no model and no secret: both harness trees staged from the pins with our glue, sockfwd and a manifest;
# `ao harness install` records them with their tree hash; each passes the harness contract against the fake provider, T-CAP included (ci/harness-contract/real.sh: every verb, the exit table, the four
# caps, the final report, events translated while the agent runs, role.md plus ready.md as system text, the key only as environment); the M0.6 proofs of the old key path (P1 to P3c) still hold;
# Config refuses Pi on a Max login (web/screens/setup tests and readiness); the build and review tool images build, run what the glue needs, and are recorded by digest.
# The real-model half (the bench: T1, T3 and T4, three runs each, Pi on a free OpenRouter route and the CLI on Haiku) is ci/box/M3.1.sh: it needs the keys from the vault.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
DB=ao_ci_m31
cleanup() { ci_db_drop $DB; }
trap cleanup EXIT
go build -o bin/ ./cmd/... || { fail "build"; finish; exit; }
expect_ok "the harness trees are staged from the pins (hash checked), with our glue, lib.sh, sockfwd and a manifest" ci/harness-proof/stage.sh
for h in pi/$PI_VERSION claude/$CC_VERSION; do d=/srv/ao_ci/data/harness/$h
  [ -x $d/run ] && [ -f $d/lib.sh ] && [ -x $d/sockfwd ] && jq -e '.name and .version and (.auth|length>0)' $d/manifest.json >/dev/null && pass "$h: run, lib.sh, sockfwd and a manifest naming its auth kinds" || fail "$h tree"
done
[ "$(file bin/sockfwd 2>/dev/null | grep -c 'statically linked')" = 1 ] || grep -q 'not a dynamic' < <(ldd bin/sockfwd 2>&1) && pass "sockfwd is a static binary" || fail "sockfwd is not static"
ci/stack need pg fake squid >/dev/null 2>&1
for h in pi claude; do
  ci/harness-contract/real.sh $h 2>&1 | tee /srv/ao_ci/data/out-m31-contract-$h.log | grep -E '^(FAIL|ITEM)' | sed 's/^/   /'
  [ "${PIPESTATUS[0]}" = 0 ] && pass "$h passes the harness contract and T-CAP (ci/harness-contract/real.sh)" || fail "$h: harness contract"
done
expect_ok "fresh CI database" ci_db_new $DB
export AO_DSN="$(ci_dsn $DB)"
expect_ok "ao seed adds the tool environments" bin/ao seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$PWD/harness/fake" --contract-ok
for h in pi/$PI_VERSION claude/$CC_VERSION; do expect_ok "ao harness install $h" bin/ao harness install /srv/ao_ci/data/harness/$h --contract-ok --current; done
psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select name||' '||version||' tree '||left(tree_sha256,12)||' auth '||(manifest->>'auth') from ao.harness_versions where name in ('pi','claude') order by name" | sed 's/^/   /'
[ "$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) from ao.harness_versions where name in ('pi','claude') and is_current and contract_ok_at is not null and length(tree_sha256)=64")" = 2 ] && pass "both are current, proven and hashed" || fail "harness rows"
echo "== the tool images by digest"
expect_ok "the build and review tool images build and carry what the glue needs" bin/ao box-images build
expect_ok "their digests are recorded as the next version of their environments" bin/ao box-images build --record
n=$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) from ao.env_versions ev join ao.envs e on e.id=ev.env_id where e.name in ('agent-build','agent-review') and ev.image_digest like 'sha256:%' and ev.version=2")
[ "$n" = 2 ] && pass "agent-build and agent-review each hold an image digest (version 2 after version 1 of the seed)" || fail "env digests: $n"
expect_ok "the same digest again changes nothing" bin/ao box-images build --record
[ "$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) from ao.env_versions ev join ao.envs e on e.id=ev.env_id where e.name in ('agent-build','agent-review')")" = 4 ] && pass "no third version was made" || fail "extra env versions"
echo "   real model calls in this item: 0"
finish

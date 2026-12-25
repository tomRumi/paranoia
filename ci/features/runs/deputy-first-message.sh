#!/usr/bin/env bash
# PAR-197, the install test of the deputy-owner's first message (no model cost, the fake provider): the seed steps of ops/deploy.sh in its order on a fresh database, the deputy-owner's
# environment (the system project's) read from the database, and both real-model harnesses started in that image the launcher's own way (/opt/harness/run start, pkg/launcher argv.go).
# The control: the same start on the plain alpine image must fail because a program the harness needs is not there. Needs podman (the CI box).
set -uo pipefail; . "$(dirname "$0")/../../harness-proof/lib.sh"
DB=ao_ci_deputy1; T=$(mktemp -d)
cleanup() { ci_db_drop $DB; rm -rf "$T"; }
trap cleanup EXIT
go build -o bin/ ./cmd/... || { fail "build"; finish; exit; }
expect_ok "the harness trees are staged from the pins" ci/harness-proof/stage.sh
ci/stack need pg fake squid >/dev/null 2>&1
expect_ok "fresh CI database" ci_db_new $DB
export AO_DSN="$(ci_dsn $DB)" AO_SKILLS_DIR=$T/skills AO_SKILLS_SCRIPT="$PWD/ops/skills/skills.sh"
echo "== the seed steps of ops/deploy.sh, in its order"
expect_ok "ao seed --install" bin/ao seed --seed-dir "$PWD/seed" --install
expect_ok "ao seed" bin/ao seed --seed-dir "$PWD/seed"
expect_ok "ao skills seed" bin/ao skills seed --seed-dir "$PWD/seed"
expect_ok "the box images are built" bin/ao box-images build
expect_ok "ao box-images build --record" bin/ao box-images build --record
IMG=$(psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "SELECT ev.image_ref||'@'||ev.image_digest FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE p.kind='system' AND ev.image_digest LIKE 'sha256:%'")
echo "   the deputy-owner's image: ${IMG:-none}"
[[ "$IMG" == localhost/ao-tools-review@sha256:* ]] && pass "the deputy-owner's environment holds the image this release builds for it, with its digest" || fail "the deputy-owner's image: ${IMG:-none with a digest}"
squid_allow provider mcphost
export ANTHROPIC_API_KEY="FAKEKEY-CANARY-$(openssl rand -hex 8)" PROVIDER_API_KEY="FAKEKEY-CANARY-$(openssl rand -hex 8)"
start() { # name harness image : sets RC and R
  local key tree; R=$(mkrun $1); inbox_msg $R AO-1 "Read /work/facts.txt with your tools."; fake_ctl oneshell
  case $2 in
    claude) role_json $R claude anthropic claude-haiku-4-5 http://provider:18200; key=ANTHROPIC_API_KEY tree=$CCDIR;;
    pi) role_json $R pi openai fake-model http://provider:18200/v1; key=PROVIDER_API_KEY tree=$PIDIR;;
  esac
  runenv $1 rw $tree --image "$3" --secret $key -- /opt/harness/run start /inbox/msg.json > $T/$1.log 2>&1; RC=$?; }
for h in claude pi; do
  echo "== $h"
  start d1-$h $h "$IMG"
  [ $RC = 0 ] && grep -q 'hello-from-tool' $R/outbox/turn-*.txt 2>/dev/null && pass "$h answers the first message in the deputy-owner's image" || { fail "$h in the deputy-owner's image: exit $RC"; tail -n 8 $T/d1-$h.log | sed 's/^/   /'; }
  start d1c-$h $h "$IMG_ALPINE"
  [ $RC != 0 ] && grep -qiE 'not found|no such file' $T/d1c-$h.log && ! podman run --rm "$IMG_ALPINE" sh -c 'command -v bash' >/dev/null 2>&1 \
    && pass "control: in an image without bash, which the harness needs, $h does not start (exit $RC; runc says 127, crun 1)" || { fail "control $h: exit $RC, not a missing program"; tail -n 8 $T/d1c-$h.log | sed 's/^/   /'; }
done
unset ANTHROPIC_API_KEY PROVIDER_API_KEY
echo "   real model calls in this item: 0"
finish

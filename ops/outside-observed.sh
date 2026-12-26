#!/usr/bin/env bash
# Slice-end step 7, "outside systems observed" (read-only: GET only, nothing is written anywhere). Every "ok" the slice reported about an outside system is checked against the system itself:
#  - for every project of the owner's config that has a connector (AO_CONFIG_DIR, a checkout of the config repository: projects/*/settings.json "connector"; ci/owner.sh): the product's own health path, `ao connhealth <slug>...` run as the app user on the owner's instance (cmd/ao/connhealth.go):
#    it asks the broker's admin socket for the connector's `health` (design 4.6), the call the engine makes (pkg/broker/adminclient.go Call, answered by Admin.runVerb, pkg/broker/connector.go), so the
#    broker holds the project's secrets and runs the connector as ao_broker. This script holds no secret and makes no second copy of the connector call. A project the owner's config has and the
#    instance does not is said in words; without owner config no project is asked, and that is said; an answer that is not the contract's JSON, or a connector that refuses, is printed in the connector's own words and is red. Needs the box's names and the sudo password's variable (ops/box-env.sh; the password is never printed) and the deployed
#    ao of this revision (slice-end step 4 deploys, step 6 checks it);
#  - the owner's instance (AO_HOST of ops/box-env.sh): /healthz says ok, and the board page with its stylesheets and scripts loads.
# Red stops slice-end. AO_OBSERVE_SITES="url url" replaces the project list with plain URLs (`ao sitehealth`, the optional helper: a front page and the files it links answer 200).
# AO_OBSERVE_AO is the ao to run on the box (default the deployed /srv/ao_app/bin/ao); AO_OBSERVE_SOCK=<path> runs the local ao against a local admin socket instead of the ssh hop (ci/gates/observed-step7.sh).
set -uo pipefail; cd "$(dirname "$0")/.."
[ -n "${AO_HOST:-}" ] || . ops/box-env.sh; rc=0   # the box's names (ops/box-env.sh), unless the caller names the instance
bin=$(mktemp -t ao-observe.XXXXXX); trap 'rm -f "$bin"' EXIT
GOFLAGS=-mod=vendor go build -o "$bin" ./cmd/ao || { echo "outside-observed: could not build ao"; exit 1; }
for u in ${AO_OBSERVE_SITES:-}; do
  echo "--- outside system: $u"
  "$bin" sitehealth "$u" | tail -n 1 | cut -c1-600; [ "${PIPESTATUS[0]}" = 0 ] || rc=1
done
if [ -z "${AO_OBSERVE_SITES:-}" ]; then
  . ci/owner.sh; slugs=""
  [ -n "$OWNER_CFG" ] || echo "--- outside systems: no connector project is asked: $NO_OWNER_CFG"
  [ -n "$OWNER_CFG" ] && { slugs=$(python3 - "$OWNER_CFG"/projects/*/settings.json <<'PY'
import json, os, sys
for f in sys.argv[1:]:
    if os.path.exists(f) and json.load(open(f)).get("connector"):
        print(os.path.basename(os.path.dirname(f)))
PY
  ) || { echo "outside-observed: a settings.json of the owner's config is unreadable"; slugs=""; rc=1; }; }
  if [ -n "$slugs" ]; then
    echo "--- outside systems: the connectors of the owner's projects, asked through the product's own health path: $(echo $slugs)"
    if [ -n "${AO_OBSERVE_SOCK:-}" ]; then
      AO_ADMIN_SOCK=$AO_OBSERVE_SOCK "$bin" connhealth $slugs 2>&1 | cut -c1-600; [ "${PIPESTATUS[0]}" = 0 ] || rc=1
    else
      [ -n "${BOX_ADMIN:-}" ] || . ops/box-env.sh
      if [ -z "$SUDO_PASS" ]; then echo "$BOX_SUDO_VAR is not set: the instance's broker cannot be asked (RED)"; rc=1; else
      printf '%s\n' "$SUDO_PASS" | ssh -o BatchMode=yes "$BOX_ADMIN" "sudo -S -p '' -u ao_app -H ${AO_OBSERVE_AO:-/srv/ao_app/bin/ao} connhealth $(echo $slugs)" 2>&1 | cut -c1-600; [ "${PIPESTATUS[1]}" = 0 ] || rc=1; fi
    fi
  fi
fi
echo "--- owner's instance: http://$AO_HOST"
h=$(curl -fsS -m 10 "http://$AO_HOST/healthz") && echo "$h" | grep -q '"ok":true' && echo "healthz ok" || { echo "healthz NOT ok: ${h:-no answer}"; rc=1; }
"$bin" sitehealth "http://$AO_HOST/board" | tail -n 1 | cut -c1-600; [ "${PIPESTATUS[0]}" = 0 ] || rc=1
[ $rc = 0 ] && echo "OUTSIDE SYSTEMS OBSERVED: all work" || echo "OUTSIDE SYSTEMS OBSERVED: RED (an outside system does not work; see above)"
exit $rc

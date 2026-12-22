#!/usr/bin/env bash
# One USER of the shared fake provider, for ci/harness-proof/P0-shared.sh: sets its own scenario, makes one request, HOLDS the fake for a while, then checks that the scenario
# and the record are still its own. usage: shared-user.sh NAME HOLD_SECONDS [recreate]   -> prints "NAME start|end|ok|clobbered <epoch>"
set -uo pipefail; . "$(dirname "$0")/lib.sh"   # sourcing it is how a user of the fake takes its lock
n=$1; hold=$2; echo "$n start $(date +%s.%N)"
[ "${3:-}" = recreate ] && { STACK_SRC=${RECREATE_SRC:?} ci/stack up fake >/dev/null 2>&1 || echo "$n stack up failed"; }   # the only way the owner recreates the fake: its inputs (ci/fake) changed
fake_ctl "scen-$n" ok
podman exec aoci-fake python3 -c "import urllib.request;urllib.request.urlopen(urllib.request.Request('http://127.0.0.1:18200/probe-$n',data=b'{}'))" 2>/dev/null || true   # a POST to an unsupported path: recorded, answered 404
sleep "$hold"
scen=$(podman exec aoci-fake python3 -c "import urllib.request,json;print(json.load(urllib.request.urlopen('http://127.0.0.1:18200/_stats'))['scen'])" 2>/dev/null)
if [ "$scen" = "scen-$n" ] && jq -e --arg p "/probe-$n" --arg s "scen-$n" 'select(.path==$p and .scen==$s)' $FK/rec.jsonl >/dev/null 2>&1; then echo "$n ok scenario=$scen"; else echo "$n clobbered scenario=${scen:-none} record_has_probe=$(grep -c "/probe-$n" $FK/rec.jsonl 2>/dev/null)"; fi
echo "$n end $(date +%s.%N)"

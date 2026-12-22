#!/usr/bin/env bash
# One USER of the stand-in model of ci/prod/m3lib.sh (aoci-wall-llm), for P0b-wallllm.sh: sets its own scenario, HOLDS the model for a while, then checks the scenario is still its own.
# usage: wallllm-user.sh NAME HOLD_SECONDS   -> prints "NAME start|end|ok|clobbered <epoch>"
set -uo pipefail; cd "$(dirname "$0")/../.."; PORT=0 RD=/tmp DB=none INST=none   # m3lib wants these names set; only llm is used
. ci/prod/m3lib.sh   # sourcing m3lib is how a user of the stand-in model takes its lock
n=$1; hold=$2; echo "$n start $(date +%s.%N)"
llm "scen-$n" ok; sleep "$hold"
scen=$(podman exec aoci-wall-llm python3 -c "import urllib.request,json;print(json.load(urllib.request.urlopen('http://127.0.0.1:8080/_stats'))['scen'])" 2>/dev/null)
[ "$scen" = "scen-$n" ] && echo "$n ok scenario=$scen" || echo "$n clobbered scenario=${scen:-none}"
echo "$n end $(date +%s.%N)"

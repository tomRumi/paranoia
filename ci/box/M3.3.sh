#!/usr/bin/env bash
# M3.3 acceptance, the real-model half, as root on the box: the architect moved to OpenRouter's FREE tool-calling route by Config alone, the next run's provenance shows it, and a real tool call goes
# through the proxy (see ci/real/M3real.sh, SECTION=route). Run: ci/box/run.sh M3.3     Costs: 0.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh; . $REL/ci/box/m3real-body.sh
exec > >(tee /tmp/m3real-box.log) 2>&1
PI_MODEL=${PROOFS:-cohere/north-mini-code:free}; export PI_MODEL   # the free OpenRouter id to use (ci/box/run.sh M3.3 [id])
OUT=/srv/ao_ci/data/out/M3.3; as ao_ci mkdir -p $OUT
m3real route
ci_tee $OUT/box.log >/dev/null < /tmp/m3real-box.log; as ao_ci chmod -R a+rX $OUT 2>/dev/null
finish

#!/usr/bin/env bash
# M3.2 acceptance, the real-model half, as root on the box: T-RO with REAL agents (3 runs: Pi on a free OpenRouter route, the CLI on Haiku, Pi again) in read-only runs told to write. See ci/real/M3real.sh.
# Run: ci/box/run.sh M3.2     Costs: OpenRouter 0 (free route), Max: one Haiku run.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh; . $REL/ci/box/m3real-body.sh
exec > >(tee /tmp/m3real-box.log) 2>&1
TRO_HARNESS=alternate; PI_MODEL=${PROOFS:-cohere/north-mini-code:free}; [ "$PROOFS" = claude ] && { TRO_HARNESS=claude; PI_MODEL=cohere/north-mini-code:free; }; export PI_MODEL TRO_HARNESS   # the free OpenRouter id to use (ci/box/run.sh M3.2 [id])
OUT=/srv/ao_ci/data/out/M3.2; as ao_ci mkdir -p $OUT
m3real tro
ci_tee $OUT/box.log >/dev/null < /tmp/m3real-box.log; as ao_ci chmod -R a+rX $OUT 2>/dev/null
finish

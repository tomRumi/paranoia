#!/usr/bin/env bash
# M5.5 acceptance, the real-model half, as root on the box: the tester in the browser environment (own image by digest, the browser seccomp profile, the egress proxy) on a clean page (3 runs) and on a page with a
# seeded overflow (3 runs), the CLI on Haiku. See SECTION=browser of ci/real/M3real.sh. Run: ci/box/run.sh M5.5     Costs: six Haiku runs on the Max; OpenRouter 0.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh; . $REL/ci/box/m3real-body.sh
exec > >(tee /tmp/m55-box.log) 2>&1
OUT=/srv/ao_ci/data/out/M5.5; as ao_ci mkdir -p $OUT
m3real browser
ci_tee $OUT/box.log >/dev/null < /tmp/m55-box.log; as ao_ci chmod -R a+rX $OUT 2>/dev/null
finish

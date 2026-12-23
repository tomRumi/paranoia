#!/usr/bin/env bash
# ops-backend, the fence proofs of the rig: a backup never overwrites (P0h), CI never writes the live instance (P0i), the nightly backup stores, keeps and states (P0j), the long-running units carry memory bounds (P0k), the box check sees each fault and only faults (P0l), the test certificate is renewed with its container (P0m). Per change.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
ci/harness-proof/stage.sh >/dev/null 2>&1; ci/stack need 2>&1 | tail -n 3
for p in P0h-backup-guard P0i-live-guard P0j-nightly-backup P0k-unit-limits P0l-box-check P0m-mcp-cert; do
  echo "== $p"; if ci/harness-proof/$p.sh 2>&1 | tee /srv/ao_ci/data/out-fence-$p.log | grep -E '^(PASS|FAIL|ITEM)|^   \[' | sed 's/^/   /' | tail -n 40; [ "${PIPESTATUS[0]}" = 0 ]; then pass "$p"; else fail "$p"; fi
done
finish

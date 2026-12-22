#!/usr/bin/env bash
# M0.6, the part that costs nothing and needs no secret: Pi and the CLI on the fake provider (P1, P2), MCP over HTTP and HTTPS (P3, P3c), the browser under the walls (P4).
# The real-key part (hms with its token, free OpenRouter model, vision, Max) needs root and OpenBao: ci/box/run.sh M0.6.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
ci/harness-proof/stage.sh >/dev/null 2>&1; ci/stack need 2>&1 | tail -n 3
for p in P1-pi-fake P2-claude-fake P3-mcp-fake P3c-mcp-tls P4-browser; do
  echo "== $p"; if ci/harness-proof/$p.sh 2>&1 | tee /srv/ao_ci/data/out-m06-$p.log | grep -E '^(PASS|FAIL|ITEM)|^   \[' | sed 's/^/   /' | tail -n 40; [ "${PIPESTATUS[0]}" = 0 ]; then pass "$p"; else fail "$p"; fi
done
finish

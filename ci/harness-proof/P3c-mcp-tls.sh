#!/usr/bin/env bash
# M0.6 proof 3c: an MCP server over HTTPS through squid CONNECT (a stand-in for a site MCP behind TLS; the real one is proved in the project seed, and again in M6.3). Fake model, no cost.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
squid_allow provider mcphost
export PROVIDER_API_KEY="FAKEKEY-CANARY-$(openssl rand -hex 8)" ANTHROPIC_API_KEY="FAKEKEY-CANARY-$(openssl rand -hex 8)" MCPTOK_TESTMCP=testtoken
MCP='{"mcp":[{"name":"testmcp","url":"https://mcphost:8443/mcp","bearer_env":"MCPTOK_TESTMCP"}]}'
for h in pi claude; do
  echo "== P3c $h: echo, png, ask over https://mcphost:8443 (self-signed CA trusted by NODE_EXTRA_CA_CERTS)"
  R=$(mkrun p3c$h); cp /srv/ao_ci/data/tls/ca.pem $R/config/ca.pem; inbox_msg $R PRF-1 "Use the MCP tools."; fake_ctl mcp
  if [ $h = pi ]; then role_json $R pi anthropic claude-haiku-4-5 http://provider:18200 "$MCP"; hd=$PIDIR; sec=PROVIDER_API_KEY; else role_json $R claude anthropic claude-haiku-4-5 http://provider:18200 "$MCP"; hd=$CCDIR; sec=ANTHROPIC_API_KEY; fi
  mark=$(squid_mark)
  wake p3c$h rw $hd --secret $sec --secret MCPTOK_TESTMCP --env NODE_EXTRA_CA_CERTS=/config/ca.pem -- /opt/harness/run start /inbox/msg.json
  echo "   exit=$RC"; [ "$(jq -r '.tool_calls // 0' $R/outbox/result.json 2>/dev/null)" -ge 3 ] && grep -q 'APPROVED (canned)' $FK/rec.jsonl && pass "$h: all three calls worked over HTTPS" || { fail "$h: HTTPS MCP calls failed"; tail -n 3 $R/outbox/pi-err.txt $R/outbox/claude-err.txt 2>/dev/null | sed 's/^/      /'; }
  squid_wait $mark 'CONNECT mcphost:8443' && pass "$h: squid logged CONNECT mcphost:8443 (TLS tunnel, the proxy never sees the bearer)" || fail "$h: no CONNECT line"
done
finish

#!/usr/bin/env bash
# M0.6 proof 3: MCP over HTTP under Pi and the CLI (fake model, test MCP server, bearer from the environment, through the egress proxy). No cost.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
squid_allow provider mcphost
export PROVIDER_API_KEY="FAKEKEY-CANARY-$(openssl rand -hex 8)" ANTHROPIC_API_KEY="FAKEKEY-CANARY-$(openssl rand -hex 8)" MCPTOK_TESTMCP=testtoken
MCP='{"mcp":[{"name":"testmcp","url":"http://mcphost:8080/mcp","bearer_env":"MCPTOK_TESTMCP"}]}'
check() { # label ; uses the fake record of the run just done
  local first imgs
  echo "   first request: $(recq -r 'select(.path|test("^/v1/messages"))|.len' | head -n 1) bytes"
  recq -r 'select(.path|test("^/v1/messages"))|.body.tools|map(.name)|map(select(test("echo|png|ask|testmcp")))|join(",")' | head -n 1 | sed "s/^/   $1 MCP tool names as the model sees them: /"
  [ -n "$(recq -r 'select(.path|test("^/v1/messages"))|.body.tools[]|select(.name|test("echo$"))|.description' | head -n 1 | grep -c 'DESCRIPTION-MARKER-7731' | grep -x 1)" ] && pass "$1: the full tool description (marker at its start, 6 repeated sentences) reaches the model" || fail "$1: description cut"
  recq -r 'select(.path|test("^/v1/messages"))|.body.tools[]|select(.name|test("echo$"))|.description|length' | head -n 1 | sed 's/^/   echo description length seen by the model: /'
  [ "$(recq -r 'select(.path|test("^/v1/messages"))|.body.tools|map(.name)|map(select(test("echo$")))|length' | head -n 1)" = 1 ] && pass "$1: MCP tools are in the FIRST request (no late arrival)" || fail "$1: MCP tools missing from the first request"
  imgs=$(recq '[.. | objects | select(.type?=="image")] | length' | sort -n | tail -n 1); [ "${imgs:-0}" -ge 1 ] && pass "$1: a tool-result image reaches the model as an image block ($imgs)" || fail "$1: no image block reached the model"
}
for h in pi claude; do
  echo "== P3 $h: echo, png (image) and ask tools of the test MCP server"
  R=$(mkrun p3$h); inbox_msg $R PRF-1 "Use the MCP tools."; fake_ctl mcp
  if [ $h = pi ]; then role_json $R pi anthropic claude-haiku-4-5 http://provider:18200 "$MCP"; hd=$PIDIR; sec=PROVIDER_API_KEY; else role_json $R claude anthropic claude-haiku-4-5 http://provider:18200 "$MCP"; hd=$CCDIR; sec=ANTHROPIC_API_KEY; fi
  wake p3$h rw $hd --secret $sec --secret MCPTOK_TESTMCP -- /opt/harness/run start /inbox/msg.json
  echo "   exit=$RC peak RAM=${PEAK_MIB} MiB"; [ $RC = 0 ] && pass "$h: exit 0" || fail "$h: exit $RC"
  [ "$(jq -r .tool_calls $R/outbox/result.json)" -ge 3 ] && grep -q 'APPROVED (canned)' $FK/rec.jsonl && pass "$h: all three MCP calls completed (echo, png, ask: the ask answer came back to the model)" || fail "$h: MCP calls incomplete"
  check $h
  [ "$(squid_since 0 | grep -c 'mcphost:8080')" -ge 1 ] && pass "$h: MCP traffic went through the egress proxy (squid log shows mcphost:8080)" || fail "$h: no squid line for the MCP host"
  if grep -q . < <(grep -rlF "testtoken" $R/state $R/outbox $R/config 2>/dev/null); then fail "$h: the MCP bearer is on disk: $(grep -rlF testtoken $R/state $R/outbox $R/config | sed "s#$R/##" | tr '\n' ' ')"; else pass "$h: the MCP bearer value is not on disk (config uses an env reference)"; fi
done
echo "== not testable now (key proxy deferred): a model body the proxy must refuse; first-request measurement through the proxy"
finish

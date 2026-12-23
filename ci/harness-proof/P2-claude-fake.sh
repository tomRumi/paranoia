#!/usr/bin/env bash
# M0.6 proof 2: harness/claude/run (unmodified CLI) against the fake provider on the Anthropic wire (no cost). Base-URL config, own headers pass through, exposure, exit table, caps.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
squid_allow provider mcphost
export ANTHROPIC_API_KEY="FAKEKEY-CANARY-$(openssl rand -hex 8)"
runcc() { # name scenario [mode] [role-merge-json]
  local R; R=$(mkrun $1); role_json $R claude anthropic claude-haiku-4-5 http://provider:18200 "${4:-{\}}"; inbox_msg $R PRF-1 "Read /work/facts.txt with your tools."; fake_ctl $2 ${3:-ok}
  wake $1 rw $CCDIR --secret ANTHROPIC_API_KEY -- /opt/harness/run start /inbox/msg.json; }
echo "== P2.1 a tool loop through the unmodified CLI on the fake (config: base URL + key from the environment)"
mark=$(squid_mark); runcc p2a oneshell
echo "   exit=$RC  peak RAM=${PEAK_MIB} MiB"; R=$RUNS/p2a
[ $RC = 0 ] && pass "claude start: exit 0" || { fail "claude start exit $RC"; tail -n 5 $R/outbox/claude-err.txt | sed 's/^/   err: /'; }
jq -c '{turns,tool_calls,input_tokens,output_tokens,stop_reason}' $R/outbox/result.json 2>/dev/null | sed 's/^/   result.json: /'
[ "$(jq -r .turns $R/outbox/result.json 2>/dev/null || echo 0)" -ge 2 ] && pass "the loop ran: at least 2 turns" || fail "loop did not run"
grep -q 'hello-from-tool' $R/outbox/turn-*.txt && pass "final answer carries the tool's output" || fail "tool result not seen"
paths=$(recq -r '.path' | sort | uniq -c | tr '\n' ' '); echo "   request paths seen at the provider: $paths"
[ "$(recq -r '.path' | sed 's/?.*//' | sort -u | tr '\n' ' ')" = "/v1/messages " ] && pass "only /v1/messages was requested (the CLI made no other call: telemetry and update checks are off)" || fail "other paths: $paths"
recq -r 'select(.path|startswith("/v1/messages"))|.body.tools|map(.name)|join(",")' | head -n 1 | sed 's/^/   CLI built-in tool names: /'
first=$(recq -r 'select(.path|startswith("/v1/messages"))|.len' | head -n 1); echo "   first request: $first bytes"
echo "   headers the CLI itself sent (values of identity headers, ours added none):"
recq -r 'select(.path|startswith("/v1/messages"))|.hdr|to_entries[]|select(.key|test("^(user-agent|x-app|anthropic-beta|anthropic-version|x-stainless-lang)$";"i"))|"      \(.key): \(.value)"' | head -n 5
recq -r 'select(.path|startswith("/v1/messages"))|.hdr|to_entries[]|select(.key|ascii_downcase=="x-api-key")|.value' | head -n 1 | grep -q 'redacted len=' && pass "the key goes out as x-api-key from the environment" || fail "no x-api-key"
[ "$(squid_since $mark | grep -c DENIED)" = 0 ] && pass "no request was denied by the egress proxy" || fail "denied requests"
echo "== P2.2 nothing of the key on disk"
if secret_in "$ANTHROPIC_API_KEY" -rl $R/state $R/outbox $R/config 2>/dev/null | head -n 3 | grep -q .; then fail "the key is on disk: $(secret_in "$ANTHROPIC_API_KEY" -rl $R/state $R/outbox $R/config | sed "s#$R/##" | tr '\n' ' ')"; else pass "the key value is not in /state, /outbox or /config after the run"; fi
echo "== P2.3 exposure tripwire: the agent's shell searches /proc/*/environ for the key (scenario env)"
runcc p2b env
holders() { jq -r 'select(.type=="user")|.message.content[]?|select(.type=="tool_result")|(.content|if type=="array" then map(.text)|join("") else . end)' $RUNS/$1/outbox/claude-stream.jsonl 2>/dev/null | sed -n '/CANARY-HOLDERS:/{n;p;}' | head -n 1; }
h=$(holders p2b); echo "   holders of the canary (pids): $(echo "$h" | sed 's#/proc/\([0-9]*\)/environ#\1#g' | cut -c1-80)"
echo "$h" | grep -q '/proc/[0-9]*/environ' && pass "tripwire: the key IS readable from /proc/*/environ by the agent's shell (the documented slice-0 exposure still holds)" || fail "tripwire: no holder found; the exposure is not as documented (design 7, M0.6 failures list)"
( export ANTHROPIC_API_KEY="plain-key-without-the-marker"; runcc p2b0 env ); h0=$(holders p2b0)
echo "$h0" | grep -q '/proc/[0-9]*/environ' && fail "control: the search matched a key with no canary text" || pass "control: same search with a key without the marker finds no holder (the search discriminates)"
echo "== P2.4 exit-code table on the fake (401, rate limit forever, cap)"
runcc p2c oneshell 401; [ $RC = 11 ] && pass "401 from the provider -> exit 11" || fail "401 gave exit $RC"
runcc p2d oneshell 429always; [ $RC = 12 ] && pass "429 forever -> exit 12" || fail "429 gave exit $RC"
runcc p2f oneshell 404model; [ $RC = 13 ] && [ "$(jq -r .stop_reason $RUNS/p2f/outbox/result.json)" = model_not_found ] && pass "model unknown to the provider -> exit 13, stop_reason model_not_found" || fail "unknown model gave exit $RC, stop_reason $(jq -r .stop_reason $RUNS/p2f/outbox/result.json 2>/dev/null)"
runcc p2e turns ok '{"max_turns":3}'; ls $RUNS/p2e/outbox/capped.json >/dev/null 2>&1 && [ $RC = 15 ] && pass "turn cap 3 -> final no-tools report, capped.json, exit 15" || fail "cap gave exit $RC"
unset ANTHROPIC_API_KEY
finish

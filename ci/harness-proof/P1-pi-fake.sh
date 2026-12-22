#!/usr/bin/env bash
# M0.6 proof 1: harness/pi/run against the fake provider (no cost). Tool loop, config by base URL, exposure of the key, exit table, caps.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
OUT=${OUT:-/srv/ao_ci/data/out/M0.6}; mkdir -p $OUT
squid_allow provider mcphost
export PROVIDER_API_KEY="FAKEKEY-CANARY-$(openssl rand -hex 8)"
runpi() { # name scenario [mode] [role-merge-json]
  local R; R=$(mkrun $1); role_json $R pi openai fake-model http://provider:18200/v1 "${4:-{\}}"; inbox_msg $R PRF-1 "Read /work/facts.txt with your tools."; fake_ctl $2 ${3:-ok}
  wake $1 rw $PIDIR --secret PROVIDER_API_KEY -- /opt/harness/run start /inbox/msg.json; }
echo "== P1.1 a real tool loop through Pi on the fake provider (config: base URL + key from the environment)"
mark=$(squid_mark); runpi p1a oneshell
echo "   exit=$RC  peak RAM=${PEAK_MIB} MiB"
[ $RC = 0 ] && pass "pi start: exit 0" || fail "pi start exit $RC"
R=$RUNS/p1a; jq -c '{turns,tool_calls,input_tokens,output_tokens,stop_reason}' $R/outbox/result.json | sed 's/^/   result.json: /'
[ "$(jq -r .turns $R/outbox/result.json)" -ge 2 ] && [ "$(jq -r .tool_calls $R/outbox/result.json)" -ge 1 ] && pass "the loop ran: at least 2 model turns and 1 tool call" || fail "loop did not run"
grep -q 'hello-from-tool' $R/outbox/turn-*.txt && pass "final answer carries the tool's output (tool result reached the model)" || fail "tool result not seen"
paths=$(recq -r '.path' | sort | uniq -c | tr '\n' ' '); echo "   request paths seen at the provider: $paths"
echo "$paths" | grep -qv 'x' ; [ "$(recq -r '.path' | sort -u | tr '\n' ' ')" = "/v1/chat/completions " ] && pass "only /v1/chat/completions was requested (no other call from Pi)" || fail "other paths: $paths"
[ "$(recq -r 'select(.path|endswith("completions"))|.body.stream' | sort -u)" = true ] && pass "requests are streamed (stream:true), as the proxy path will need" || fail "not streamed"
recq -r 'select(.path|endswith("completions"))|.body.tools|map(.function.name)|join(",")' | head -n 1 | sed 's/^/   Pi built-in tool names: /'
first=$(recq -r 'select(.path|endswith("completions"))|.len' | head -n 1); ntools=$(recq -r 'select(.path|endswith("completions"))|.body.tools|length' | head -n 1); echo "   first request: $first bytes, $ntools tools"
recq -r 'select(.path|endswith("completions"))|.hdr|to_entries[]|select(.key|ascii_downcase=="authorization")|.value' | head -n 1 | grep -q 'redacted len=' && pass "the key goes out as Authorization: Bearer from the environment (fake recorded its length only)" || fail "no auth header"
squid_since $mark | awk '{print $5}' | sort | uniq -c | sed 's/^/   squid: /'
[ "$(squid_since $mark | grep -c DENIED)" = 0 ] && pass "no request was denied; the only host reached is the fake provider (egress wall: Pi made no other call)" || fail "denied requests"
echo "== P1.2 nothing of the key on disk"
if secret_in "$PROVIDER_API_KEY" -rl $R/state $R/outbox $R/config 2>/dev/null | head -n 3 | grep -q .; then fail "the key is on disk: $(secret_in "$PROVIDER_API_KEY" -rl $R/state $R/outbox $R/config | sed "s#$R/##" | tr '\n' ' ')"; else pass "the key value is not in /state, /outbox or /config after the run"; fi
echo "== P1.3 exposure tripwire: the agent's shell searches /proc/*/environ for the key (scenario env)"
# The accepted slice-0 exposure (design 7): with env delivery the shell CAN read the key. This is a tripwire, not a note:
# it FAILS when the key is not found (then the exposure changed: update design 7 and this expectation together), and a control
# run with a key that has no canary text must NOT be found (proves the search can tell).
mark=$(squid_mark); runpi p1b env
holders() { jq -r 'select(.type=="message_end" and .message.role=="toolResult")|.message.content[]?|select(.type=="text")|.text' $RUNS/$1/outbox/pi-events.jsonl 2>/dev/null | sed -n '/CANARY-HOLDERS:/{n;p;}' | head -n 1; }
h=$(holders p1b); echo "   holders of the canary (pids): $(echo "$h" | sed 's#/proc/\([0-9]*\)/environ#\1#g' | cut -c1-80)"
echo "$h" | grep -q '/proc/[0-9]*/environ' && pass "tripwire: the key IS readable from /proc/*/environ by the agent's shell (the documented slice-0 exposure still holds)" || fail "tripwire: the search found no holder; the exposure is not as documented (design 7, M0.6 failures list)"
( export PROVIDER_API_KEY="plain-key-without-the-marker"; runpi p1b0 env ); h0=$(holders p1b0)
echo "$h0" | grep -q '/proc/[0-9]*/environ' && fail "control: the search matched a key with no canary text (search cannot tell)" || pass "control: same search with a key without the marker finds no holder (the search discriminates)"
echo "== P1.4 exit-code table on the fake (401, rate limit forever, cap)"
runpi p1c oneshell 401; [ $RC = 11 ] && pass "401 from the provider -> exit 11" || fail "401 gave exit $RC"
runpi p1d oneshell 429always; [ $RC = 12 ] && pass "429 forever -> exit 12" || fail "429 gave exit $RC"
runpi p1e turns ok '{"max_turns":3}'; ls $RUNS/p1e/outbox/capped.json >/dev/null 2>&1 && [ $RC = 15 ] && pass "turn cap 3 -> final no-tools report, capped.json, exit 15" || fail "cap gave exit $RC"
head -c 200 $RUNS/p1e/outbox/turn-*.txt 2>/dev/null | sed 's/^/   final report: /'; echo
unset PROVIDER_API_KEY
finish

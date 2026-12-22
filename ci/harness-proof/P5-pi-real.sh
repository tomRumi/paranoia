#!/usr/bin/env bash
# M0.6 proof 5: Pi on a REAL free OpenRouter model, key from the environment (PROVIDER_API_KEY, from OpenBao by the box script), through squid CONNECT.
# Spend rule: free models only. Candidates are tried in order until one answers; at most 3 runs.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
: "${PROVIDER_API_KEY:?}"
squid_allow openrouter.ai
echo "== P5 Pi + real free model, real tool loop, through squid (CONNECT openrouter.ai:443)"
got=0; runs=0
for m in cohere/north-mini-code:free nvidia/nemotron-3.5-lightning:free recursive/flint-v1.0:free; do
  runs=$((runs+1)); n=p5r$runs; R=$(mkrun $n)
  role_json $R pi openai "$m" https://openrouter.ai/api/v1 '{"images":false,"max_turns":10}'
  inbox_msg $R PRF-1 "Use your bash or read tool to read the file /work/facts.txt, then answer with only the number that follows MAGIC= in it."
  mark=$(squid_mark); RUN_TIMEOUT=240 wake $n rw $PIDIR --secret PROVIDER_API_KEY -- /opt/harness/run start /inbox/msg.json; sleep 2
  echo "   run $runs: model=$m exit=$RC peak RAM=${PEAK_MIB} MiB"; jq -c '{turns,tool_calls,input_tokens,output_tokens,cache_tokens}' $R/outbox/result.json 2>/dev/null | sed 's/^/   result.json: /'
  head -c 200 $R/outbox/turn-*.txt 2>/dev/null | sed 's/^/   answer: /'; echo
  if [ $RC = 0 ] && grep -q 4217 $R/outbox/turn-*.txt 2>/dev/null && [ "$(jq -r '.tool_calls // 0' $R/outbox/result.json)" -ge 1 ]; then got=1; break; fi
  tail -n 2 $R/outbox/pi-err.txt 2>/dev/null | sed 's/^/   err: /' | cut -c1-200
done
[ $got = 1 ] && pass "Pi completed a real tool loop on $m through the egress proxy (answer 4217 after reading the file with a tool)" || fail "no free model completed the loop in $runs runs"
squid_since $mark | awk '{print $4, $5}' | sort | uniq -c | sed 's/^/   squid: /'
[ "$(squid_since $mark | grep -c DENIED)" = 0 ] && [ "$(squid_since $mark | grep -c 'CONNECT openrouter.ai:443')" -ge 1 ] && pass "only CONNECT openrouter.ai:443 appears; nothing else was contacted (Pi honours HTTPS_PROXY; no phone-home)" || fail "unexpected squid lines"
if grep -q . < <(secret_in "$PROVIDER_API_KEY" -rl $RUNS/p5r* 2>/dev/null); then fail "the OpenRouter key is on disk: $(secret_in "$PROVIDER_API_KEY" -rl $RUNS/p5r* | tr '\n' ' ')"; else pass "the OpenRouter key value is not in any run directory (state, outbox, config)"; fi
echo "   runs on real models: $runs (all free ids)"
finish

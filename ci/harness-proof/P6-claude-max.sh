#!/usr/bin/env bash
# M0.6 proof 6: the unmodified CLI on Max through ITS OWN login path (CLAUDE_CODE_OAUTH_TOKEN in its environment). Haiku one tool call, then Sonnet one call.
# The token is visible to the agent's shell by construction here (and nothing can change that for a Max token: no proxy swap is offered). Real Max usage: 2 runs.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
: "${CLAUDE_CODE_OAUTH_TOKEN:?}"
squid_allow api.anthropic.com
cc() { # name model
  local R; R=$(mkrun $1); role_json $R claude anthropic "$2" "" '{"max_turns":6,"images":true}'
  inbox_msg $R PRF-1 "Use the Bash tool exactly once to run: cat /work/facts.txt  Then answer with only the number that follows MAGIC= in it."
  wake $1 rw $CCDIR --secret CLAUDE_CODE_OAUTH_TOKEN -- /opt/harness/run start /inbox/msg.json; sleep 2; }
for spec in "p6a claude-haiku-4-5" "p6b claude-sonnet-5-5"; do set -- $spec
  echo "== P6 $2: one tool call on Max"
  mark=$(squid_mark); cc $1 $2; R=$RUNS/$1
  echo "   exit=$RC peak RAM=${PEAK_MIB} MiB"; jq -c '{turns,tool_calls,input_tokens,output_tokens,cache_tokens,cost_usd}' $R/outbox/result.json 2>/dev/null | sed 's/^/   result.json: /'
  head -c 200 $R/outbox/turn-*.txt 2>/dev/null | sed 's/^/   answer: /'; echo
  if [ $RC = 0 ] && grep -q 4217 $R/outbox/turn-*.txt && [ "$(jq -r '.tool_calls // 0' $R/outbox/result.json)" -ge 1 ]; then pass "$2: the CLI answered 4217 after one Bash tool call (exit 0)"
  else fail "$2: exit $RC. The exact answer follows:"; jq -r 'select(.type=="result")|"   result event: is_error=\(.is_error) subtype=\(.subtype) text=\(.result|tostring|.[0:300])"' $R/outbox/claude-stream.jsonl 2>/dev/null | tail -n 2; tail -c 400 $R/outbox/claude-err.txt 2>/dev/null | sed 's/^/   stderr: /'; fi
  squid_since $mark | awk '{print $4, $5}' | sort | uniq -c | sed 's/^/   squid: /'
  [ "$(squid_since $mark | grep -c DENIED)" = 0 ] && grep -q 'CONNECT api.anthropic.com:443' < <(squid_since $mark) && ! squid_since $mark | grep -v 'api.anthropic.com' | grep -q CONNECT && pass "$2: the only host contacted is api.anthropic.com:443 through squid (telemetry and update checks are off)" || fail "$2: unexpected squid lines"
done
if grep -q . < <(secret_in "$CLAUDE_CODE_OAUTH_TOKEN" -rl $RUNS/p6a $RUNS/p6b 2>/dev/null); then fail "the Max token is on disk: $(secret_in "$CLAUDE_CODE_OAUTH_TOKEN" -rl $RUNS/p6a $RUNS/p6b | sed "s#$RUNS/##" | tr '\n' ' ')"; else pass "the Max token value is not in /state, /outbox or /config after the runs (the CLI keeps it in memory, not on disk)"; fi
echo "== P6.3 fail closed: no route to api.anthropic.com in the allow-list"
squid_allow provider; R=$(mkrun p6c); role_json $R claude anthropic claude-haiku-4-5 "" '{"max_turns":3}'; inbox_msg $R PRF-1 "Say hi."
t0=$(date +%s); wake p6c rw $CCDIR --secret CLAUDE_CODE_OAUTH_TOKEN -- /opt/harness/run start /inbox/msg.json; t1=$(date +%s)
[ $RC != 0 ] && pass "with api.anthropic.com off the list the run fails (exit $RC after $((t1-t0)) s): there is no other way out" || fail "run succeeded without an allowed route"
echo "   real model runs on Max in this proof: 2 (+1 failed-closed attempt that reaches no provider)"
finish

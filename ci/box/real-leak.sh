#!/usr/bin/env bash
# ci/box/real-leak.sh pi|claude : as root on the box, ONE real-model run (ci/harness-bench/leakproof.sh) for findings 1 and 2 of the slice-3 review: claude = the CLI on Haiku with the Max token, pi = deepseek
# on OpenRouter (the one paid route the owner named; the key has a 1 USD daily limit: limit_remaining is read first and the run is refused under 0.30, the cost is printed after). The keys are read
# from the vault (read only), handed to ONE process by environment name, and looked for by value in everything the run left. Run: ci/box/run.sh real-leak pi   and   ci/box/run.sh real-leak claude
set -uo pipefail; . $REL/ci/box/boxlib-body.sh
H=${PROOFS%% *}; case "$H" in pi|claude) ;; *) echo "usage: ci/box/run.sh real-leak pi|claude"; exit 2;; esac
bt=$(role_token broker); [ -n "$bt" ] && pass "AppRole token (ao-broker, read only)" || { fail "approle token"; finish; exit; }
OR=$(bao_read "$bt" agent_orchestrator providers/openrouter api_key); CC=$(bao_read "$bt" agent_orchestrator providers/anthropic oauth_token)
[ -n "$OR" ] && [ -n "$CC" ] && pass "both keys read (${#OR} and ${#CC} chars, not shown)" || { fail "a key is missing"; finish; exit; }
key() { curl -s -H @<(printf 'Authorization: Bearer %s' "$OR") https://openrouter.ai/api/v1/key | jq -c '.data|{usage,limit,limit_remaining}'; }
if [ $H = pi ]; then
  k=$(key); echo "OpenRouter key before: $k"; rem=$(jq -r '.limit_remaining // 0' <<<"$k"); U0=$(jq -r .usage <<<"$k")
  python3 -c "import sys; sys.exit(0 if float('$rem')>=0.30 else 1)" || { fail "limit_remaining $rem is under 0.30: no paid run"; finish; exit; }
fi
as ao_ci bash -c "cd $SRC && . ci/lib.sh && go build -o bin/ ./cmd/... && ci/harness-proof/stage.sh >/dev/null && ci/stack up fake squid >/dev/null 2>&1 && echo stack-ok" 2>&1 | tail -n 1 | sed 's/^/   /'
export PROVIDER_API_KEY="$OR" CLAUDE_CODE_OAUTH_TOKEN="$CC"
( cd / && sudo --preserve-env=PROVIDER_API_KEY,CLAUDE_CODE_OAUTH_TOKEN -u ao_ci -H env XDG_RUNTIME_DIR=/run/user/$(id -u ao_ci) bash -c "cd $SRC && flock /srv/ao_ci/s3.lock nice -n 10 ci/harness-bench/leakproof.sh $H" ) 2>&1 | tee /tmp/real-leak-$H.log | sed 's/^/   /'
unset PROVIDER_API_KEY CLAUDE_CODE_OAUTH_TOKEN
grep -q '^exit 0 ' /tmp/real-leak-$H.log && pass "finding 1: the deliver with a foreign marker ended 0 on a real model" || fail "finding 1: the run did not end 0"
grep -q '^session_note: NONE' /tmp/real-leak-$H.log && fail "finding 1: no session_note" || pass "finding 1: the run said it started a new conversation"
grep -q '^RESULT key in no stored file' /tmp/real-leak-$H.log && pass "finding 2: the key is in no file the run stored" || fail "finding 2: the key is stored"
leak=0; for v in "$OR" "$CC"; do { secret_in "$v" -l /tmp/real-leak-$H.log; ci_secret_in "$v" "-rl /srv/ao_ci/data/runs/leak-$H"; } 2>/dev/null | grep -q . && leak=1; done
[ $leak = 0 ] && pass "neither key is in the output or the run directory" || fail "a key is on disk or in output"
if [ $H = pi ]; then k=$(key); echo "OpenRouter key after: $k"; echo "   cost: $(python3 -c "print(round($(jq -r .usage <<<"$k")-$U0,6))") USD (counter lags a few seconds)"; fi
finish

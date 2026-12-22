#!/usr/bin/env bash
# M3.1 acceptance, the real-model half, as root on the box (backlog M3.1 "Bench"): S2b's T1, T3 and T4, three runs each, with the product's glue: Pi on a FREE OpenRouter route (the key has cents; a free
# model may log its prompts, so the scratch repo carries no real project content) and the unmodified Claude CLI on Haiku (the owner's Max, unattended use accepted). The two are alternated run by run.
# The keys are read from OpenBao (read only) and handed to ONE process by environment name; nothing is printed but their length. $PROOFS may hold the free model id to use for Pi.
# Run: ci/box/run.sh M3.1 [openrouter-model-id | "pi <id>" | claude]   Costs: OpenRouter 0 (free ids only; the usage counter before and after is printed), Max: Haiku, 3 x 3 runs.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh
exec > >(tee /tmp/m31-box.log) 2>&1
OUT=/srv/ao_ci/data/out/M3.1; as ao_ci mkdir -p $OUT; RES=$OUT/results-$(date +%H%M%S).jsonl
# $PROOFS: nothing (both harnesses, the default free model), a free model id (both), "pi <id>" (Pi alone on that id) or "claude" (the CLI alone)
HS="pi claude"; PIMODEL=${PROOFS:-cohere/north-mini-code:free}
TASKS="t1 t3 t4"; RUNS=3; case "$PROOFS" in "t4once "*) TASKS=t4; RUNS=1; PROOFS=${PROOFS#t4once };; esac   # t4once: one T4 run per harness (a re-grade after a fixture fix), nothing else
case "$PROOFS" in "pi "*) HS=pi; PIMODEL=${PROOFS#pi };; claude) HS=claude; PIMODEL=cohere/north-mini-code:free;; esac
SPEND=""; case "$PIMODEL" in *:free) ;; deepseek/deepseek-v4.1-flash) SPEND=0.80;; *) echo "REFUSED: $PIMODEL is neither a free route nor the one paid route the owner named (deepseek/deepseek-v4.1-flash, stop at 0.80 USD)."; exit 2;; esac
echo "== 0. stage the trees, the images and the test stack (as ao_ci)"
as ao_ci bash -c "cd $SRC && . ci/lib.sh && go build -o bin/ ./cmd/... && ci/harness-proof/stage.sh >/dev/null && ci/stack up fake squid >/dev/null 2>&1 && bin/ao box-images build && podman build -q -t localhost/ao-bench:1 -f ci/harness-bench/Containerfile ci/harness-bench >/dev/null && echo images-ok" 2>&1 | tail -n 6 | sed 's/^/   /'
bt=$(role_token broker); [ -n "$bt" ] && pass "AppRole token (ao-broker, read only)" || fail "approle token"
OR_KEY=$(bao_read "$bt" agent_orchestrator providers/openrouter api_key); CC_TOKEN=$(bao_read "$bt" agent_orchestrator providers/anthropic oauth_token)
[ -n "$OR_KEY" ] && pass "OpenRouter key read (${#OR_KEY} chars, not shown)" || fail "no openrouter key"
[ -n "$CC_TOKEN" ] && pass "Claude token read (${#CC_TOKEN} chars, not shown)" || fail "no claude token"
usage() { curl -s -H @<(printf 'Authorization: Bearer %s' "$OR_KEY") https://openrouter.ai/api/v1/key | jq -c '.data|{usage,limit,limit_remaining,is_free_tier}'; }
echo "OpenRouter key before: $(usage)"; U0=$(usage | jq -r .usage)
export PROVIDER_API_KEY="$OR_KEY" CLAUDE_CODE_OAUTH_TOKEN="$CC_TOKEN"
echo "== 1. the bench: T1, T3, T4, three runs each, alternating Pi ($PIMODEL) and the CLI (claude-haiku-4-5)"
( cd / && sudo --preserve-env=PROVIDER_API_KEY,CLAUDE_CODE_OAUTH_TOKEN -u ao_ci -H env XDG_RUNTIME_DIR=/run/user/$(id -u ao_ci) BENCH_OUT=$RES BENCH_TASKS="$TASKS" BENCH_RUNS=$RUNS ${SPEND:+BENCH_SPEND_STOP=$SPEND MAXOUT=16384} bash -c "cd $SRC && flock /srv/ao_ci/s3.lock nice -n 10 ci/harness-bench/bench.sh '$HS' '$PIMODEL'" ) 2>&1 | ci_tee $OUT/bench.txt | sed 's/^/   /'
rc=${PIPESTATUS[0]}; [ "$rc" = 0 ] && pass "the bench ran to its end" || fail "bench exit $rc"
tot=$(as ao_ci jq -s 'length' $RES 2>/dev/null || echo 0); echo "   real-model runs made: $tot"
for h in $HS; do for t in $TASKS; do
  ok=$(as ao_ci jq -s --arg h $h --arg t $t 'map(select(.harness==$h and .task==$t and .infra!=true and .passed==true))|length' $RES); n=$(as ao_ci jq -s --arg h $h --arg t $t 'map(select(.harness==$h and .task==$t and .infra!=true))|length' $RES)
  need=$((RUNS<2?RUNS:2)); [ "${n:-0}" -ge $need ] && [ "${ok:-0}" -ge $need ] && pass "$h $t: $ok of $n passed (at least 2 of 3)" || fail "$h $t: $ok of ${n:-0} passed (below 2 of 3, or too many provider failures to judge: infra runs are not counted)"
done; done
echo "OpenRouter key after: $(usage)"; U1=$(usage | jq -r .usage); echo "   cost of this box run on OpenRouter: $(python3 -c "print(round($U1-$U0,6))") USD (counter lags a few seconds)"
echo "== no secret in any output or run directory"
leak=0; for v in "$OR_KEY" "$CC_TOKEN"; do [ -n "$v" ] || continue; if { secret_in "$v" -l /tmp/m31-box.log; ci_secret_in "$v" "-rl $OUT /srv/ao_ci/data/runs/bench-* /srv/ao_ci/data/bench"; } 2>/dev/null | grep -q .; then leak=1; fi; done
[ $leak = 0 ] && pass "neither the OpenRouter key nor the Claude token appears in the output, any run directory or the results" || fail "a real credential value is on disk or in output"
ci_tee $OUT/box.log >/dev/null < /tmp/m31-box.log; as ao_ci chmod -R a+rX $OUT 2>/dev/null
finish

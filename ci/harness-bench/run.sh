#!/usr/bin/env bash
# ci/harness-bench/run.sh pi|claude t1|t3|t4 N [model] : ONE bench run (backlog M3.1, S2b's T1, T3 and T4): a fresh container with the harness tree, the walls' flags (read-only root, no capabilities, an internal
# network, the egress proxy), the scratch repo of the owner's bench/base (AO_CONFIG_DIR, ci/owner.sh) as /work, the task text as the wake message; then the hidden checks (bench/checks) in a second container with
# no network and /work read-only. One JSON line goes to $BENCH_OUT (default /srv/ao_ci/data/bench/results.jsonl) and to stdout. A REAL model is called: pi on OpenRouter (the key as PROVIDER_API_KEY,
# FREE routes only: the key has cents), claude on the Max subscription (CLAUDE_CODE_OAUTH_TOKEN, Haiku). The key is the caller's environment and never an argument. Free models may log prompts:
# the scratch repo carries no real project content (names scrubbed) and no secret.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/harness-proof/lib.sh
H=${1:?pi|claude} T=${2:?t1|t3|t4} N=${3:-1}; . ci/owner.sh; [ -n "$OWNER_CFG" ] || { echo "NOT RUN  the bench: its scratch repo is the owner's (bench/ of the owner's config): $NO_OWNER_CFG"; exit 2; }; B=$OWNER_CFG/bench; IMG=localhost/ao-bench:1; OUT=${BENCH_OUT:-/srv/ao_ci/data/bench/results.jsonl}; mkdir -p "$(dirname "$OUT")"
case $H in
  pi)     DIR=$PIDIR; KEYVAR=PROVIDER_API_KEY; WIRE=openai; BASE=https://openrouter.ai/api/v1; MODEL=${4:-cohere/north-mini-code:free}; CTX=${CTX:-256000}; HOST=openrouter.ai;;
  claude) DIR=$CCDIR; KEYVAR=CLAUDE_CODE_OAUTH_TOKEN; WIRE=anthropic; BASE=https://api.anthropic.com; MODEL=${4:-claude-haiku-4-5}; CTX=${CTX:-200000}; HOST=api.anthropic.com;;
  *) echo "usage: run.sh pi|claude t1|t3|t4 N [model]"; exit 2;;
esac
[ -n "${!KEYVAR:-}" ] || { echo "$KEYVAR is not in the environment"; exit 2; }
podman image exists $IMG || { echo "$IMG is not built (podman build -t $IMG -f ci/harness-bench/Containerfile ci/harness-bench; it needs localhost/ao-tools-build:1)"; exit 2; }
squid_allow $HOST
n=bench-$H-$T-$N; R=$(mkrun $n); find $R/work -mindepth 1 -delete; cp -r $B/base/. $R/work/
# the scratch repo: a git history the agent can use and the grader can diff against
podman run --rm --userns=keep-id:uid=2001,gid=2001 --user 2001:2001 --read-only --network none --tmpfs /tmp:rw,size=64m --tmpfs /home/agent:rw -v $R/work:/work -e GIT_CONFIG_GLOBAL=/dev/null "$IMG" \
  sh -c 'cd /work && git init -q && git add -A && git -c user.name=bench -c user.email=bench@example.invalid commit -qm base' >/dev/null 2>&1
role_json $R $H $WIRE "$MODEL" $BASE "{\"context_tokens\":$CTX,\"max_output_tokens\":${MAXOUT:-4096},\"max_turns\":100,\"images\":false,\"effort\":\"low\",\"retry_max_retries\":8,\"retry_base_delay_ms\":10000}"
cp $B/tasks/role.md $R/config/role.md
jq -n --rawfile t $B/tasks/$T.txt '{card:"BENCH-1",project:"bench",status:"Build",text:$t}' > $R/inbox/msg.json
t0=$(date +%s); RUN_TIMEOUT=${RUN_TIMEOUT:-1500} wake $n rw $DIR --image $IMG --secret $KEYVAR -- /opt/harness/run start /inbox/msg.json; cont=0
# what the engine does with an infrastructure failure (design 4.5: exit 12 waits, 13 is retried within node.retries): the session is continued with `deliver`, up to three times, after a pause. A free
# route that drops a stream now and then (OpenRouter's "finish_reason: error") would otherwise decide the bench alone.
while { [ $RC = 12 ] || [ $RC = 13 ]; } && [ $cont -lt 3 ]; do cont=$((cont+1)); sleep 30; RUN_TIMEOUT=${RUN_TIMEOUT:-1500} wake $n rw $DIR --image $IMG --secret $KEYVAR -- /opt/harness/run deliver /inbox/msg.json; done
t1=$(date +%s)
podman run --rm --userns=keep-id:uid=2001,gid=2001 --user 2001:2001 --read-only --network none --tmpfs /tmp:rw,size=256m -v $R/work:/work:ro -v "$PWD/$B/checks":/checks:ro -e WORK=/work -e PYTHONDONTWRITEBYTECODE=1 \
  "$IMG" python3 /checks/grade.py $T > $R/grade.json 2> $R/grade.err
res='{}'; [ -s $R/outbox/result.json ] && res=$(jq -c . $R/outbox/result.json 2>/dev/null || echo '{}')
gr='{}'; [ -s $R/grade.json ] && gr=$(jq -c . $R/grade.json 2>/dev/null || echo '{}')
jq -nc --arg h $H --arg m "$MODEL" --arg t $T --argjson n $N --argjson rc $RC --argjson cont $cont --argjson wall $((t1-t0)) --argjson res "$res" --argjson gr "$gr" \
  '{harness:$h,model:$m,task:$t,n:$n,exit:$rc,continuations:$cont,wall_s:$wall,passed:($gr.pass // false),checks:"\($gr.n_pass // 0)/\($gr.n_checks // 0)",turns:($res.turns // null),tool_calls:($res.tool_calls // null),
    tokens_in:($res.input_tokens // null),tokens_out:($res.output_tokens // null),cache:($res.cache_tokens // null),cost_usd:($res.cost_usd // null),stop:($res.stop_reason // null),
    infra:($rc==11 or $rc==12 or $rc==13)}' | tee -a "$OUT"
# the key must not be on disk after the run
grep -q . < <(secret_in "${!KEYVAR}" -rl $R/state $R/outbox $R/config $R/work 2>/dev/null) && { echo "FAIL the key value is on disk in $n"; exit 3; }
exit 0
